package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/update"
)

// Updates: Exams checks its GitHub releases now and then, and an
// administrator installs a newer one from Settings › Updates.

type updateState struct {
	mu        sync.Mutex
	latest    *update.Release
	err       string
	checkedAt time.Time
}

// UpdateStatus is what Settings shows about updates.
type UpdateStatus struct {
	Enabled   bool // a release build (not "dev")
	Latest    *update.Release
	Available bool
	Error     string
	CheckedAt time.Time
}

func (s *Server) version() string {
	if s.settings == nil {
		return "dev"
	}
	return s.settings.Version
}

func (s *Server) updateStatus() UpdateStatus {
	s.updates.mu.Lock()
	defer s.updates.mu.Unlock()
	st := UpdateStatus{Enabled: s.version() != "dev" && s.version() != "", Latest: s.updates.latest,
		Error: s.updates.err, CheckedAt: s.updates.checkedAt}
	st.Available = st.Enabled && st.Latest != nil && update.Newer(st.Latest.Version, s.version())
	return st
}

// checkUpdate asks GitHub for the latest release and remembers the answer.
func (s *Server) checkUpdate(ctx context.Context) {
	if s.version() == "dev" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, err := update.Latest(ctx)
	s.updates.mu.Lock()
	defer s.updates.mu.Unlock()
	s.updates.checkedAt = s.now()
	if err != nil {
		s.updates.err = err.Error()
		return
	}
	s.updates.latest, s.updates.err = &r, ""
}

// StartUpdateChecks looks for a newer release soon after starting, then
// every 6 hours, so Settings can say when one is available.
func (s *Server) StartUpdateChecks(ctx context.Context) {
	if s.version() == "dev" {
		return
	}
	go func() {
		// Right after start-up (once it's listening), then every 6 hours.
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				s.checkUpdate(ctx)
				timer.Reset(6 * time.Hour)
			}
		}
	}()
}

func (s *Server) checkForUpdate(w http.ResponseWriter, r *http.Request, _ *auth.User) {
	if s.settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings can't be changed here.")
		return
	}
	s.checkUpdate(r.Context())
	st := s.updateStatus()
	notice := "Exams is up to date."
	switch {
	case !st.Enabled:
		notice = "This is a development build: it isn't updated automatically."
	case st.Error != "":
		notice = "Couldn't check for updates: " + st.Error
	case st.Available:
		notice = "Exams " + st.Latest.Version + " is available."
	}
	back(w, r, "/settings#updates", notice)
}

func (s *Server) installUpdate(w http.ResponseWriter, r *http.Request, user *auth.User) {
	if s.settings == nil || s.settings.Relaunch == nil {
		s.fail(w, r, http.StatusNotFound, "Settings can't be changed here.")
		return
	}
	// While an exam is live, only when the administrator says so: the
	// restart drops students' connection for a moment.
	live, err := s.store.LiveExams(r.Context(), s.now())
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	if len(live) > 0 && r.PostFormValue("force") != "1" {
		back(w, r, "/settings#updates", strings.Join(live, ", ")+" is live. Update once it has closed, or choose Update anyway.")
		return
	}
	if s.version() == "dev" {
		back(w, r, "/settings#updates", "This is a development build: it isn't updated automatically.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	latest, err := update.Latest(ctx)
	if err != nil {
		back(w, r, "/settings#updates", "Couldn't update: "+err.Error())
		return
	}
	if !update.Newer(latest.Version, s.version()) {
		back(w, r, "/settings#updates", "Exams is already up to date.")
		return
	}
	if err := update.Install(ctx, latest); err != nil {
		slog.Error("update failed", "to", latest.Version, "error", err)
		back(w, r, "/settings#updates", "Couldn't update: "+err.Error())
		return
	}
	slog.Info("updated; restarting", "from", s.version(), "to", latest.Version, "by", user.Sub, "live_exams", len(live))
	relaunch := s.settings.Relaunch
	go func() {
		time.Sleep(500 * time.Millisecond) // let this page reach the browser first
		relaunch()
	}()
	s.render(w, r, http.StatusOK, "restarting.html", map[string]any{
		"Then":    "/settings?notice=" + url.QueryEscape("Updated to Exams "+latest.Version+".") + "#updates",
		"Message": "Exams is updating to " + latest.Version + " and restarting.",
	})
}
