package web

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/penlumen/penlumen.ams/internal/auth"
)

// Live view: an invigilator watching a student's camera and screen as they
// write. Nothing is recorded. The exam screen sends a small picture of each
// about once a second, and only while someone is watching; the latest one
// is kept in memory, and replaced, until nobody has looked for a while.

const (
	// watchFor: a student counts as watched this long after the last look.
	watchFor = 10 * time.Second
	// staleAfter: an older picture isn't shown (the student's page stopped).
	staleAfter = 15 * time.Second
	// forgetAfter: pictures nobody looked at for this long are dropped.
	forgetAfter = time.Minute
)

type liveFrame struct {
	camera, screen []byte
	sent, watched  time.Time
}

type liveFrames struct {
	mu sync.Mutex
	m  map[string]*liveFrame
}

// put keeps the latest picture from a student's exam screen and says
// whether anyone is watching (an empty picture only asks).
func (l *liveFrames) put(attempt, source string, img []byte, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*liveFrame{}
	}
	for id, f := range l.m {
		if now.Sub(f.watched) > forgetAfter {
			delete(l.m, id)
		}
	}
	f := l.m[attempt]
	if f == nil {
		return false
	}
	if len(img) > 0 {
		if source == "camera" {
			f.camera = img
		} else {
			f.screen = img
		}
		f.sent = now
	}
	return now.Sub(f.watched) < watchFor
}

// look is an invigilator looking: it gives the latest picture, if recent.
func (l *liveFrames) look(attempt, source string, now time.Time) []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*liveFrame{}
	}
	f := l.m[attempt]
	if f == nil {
		f = &liveFrame{}
		l.m[attempt] = f
	}
	f.watched = now
	if now.Sub(f.sent) > staleAfter {
		return nil
	}
	if source == "camera" {
		return f.camera
	}
	return f.screen
}

// stop forgets a student's pictures (they finished).
func (l *liveFrames) stop(attempt string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, attempt)
}

// liveUpload is the exam screen sending its latest camera or screen
// picture, or asking (with none) whether anyone is watching.
func (s *Server) liveUpload(w http.ResponseWriter, r *http.Request, user *auth.User) {
	r.Header.Set("Accept", "application/json")
	at, ok := s.loadAttempt(w, r, user)
	if !ok {
		return
	}
	a, err := s.store.Assessment(r.Context(), at.AssessmentID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	source := r.URL.Query().Get("source")
	if !a.Settings.Proctoring || (source != "camera" && source != "screen") {
		s.fail(w, r, http.StatusBadRequest, "Bad picture.")
		return
	}
	img, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPhoto))
	if err != nil || (len(img) > 0 && !bytes.HasPrefix(img, []byte{0xFF, 0xD8, 0xFF})) {
		s.fail(w, r, http.StatusBadRequest, "Bad picture.")
		return
	}
	watching := false
	if at.Open(s.now()) {
		watching = s.live.put(at.ID, source, img, s.now())
	} else {
		s.live.stop(at.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, `{"watching":%t}`, watching)
}

// liveFrame is the latest camera or screen picture of a student writing,
// for the evidence page's live view. 204 means none yet.
func (s *Server) liveFrame(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, at, ok := s.evidenceAttempt(w, r, user)
	if !ok {
		return
	}
	source := r.PathValue("source")
	if !a.Settings.Proctoring || (source != "camera" && source != "screen") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !at.Open(s.now()) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	img := s.live.look(at.ID, source, s.now())
	if img == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Write(img)
}
