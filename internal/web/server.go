// Package web holds the HTTP routes and the pages people see. Pages are
// rendered on the server with html/template and styled with Tailwind; the
// exam screen adds a little JavaScript (static/exam.js) for autosave and the
// timer, and the live monitor refreshes itself.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/db"
	"github.com/penlumen/penlumen.aes/internal/directory"
	"github.com/penlumen/penlumen.aes/internal/richtext"
	"github.com/penlumen/penlumen.aes/internal/schoolsync"
	"github.com/penlumen/penlumen.aes/internal/sms"
	"github.com/penlumen/penlumen.aes/internal/store"
	"github.com/penlumen/penlumen.aes/internal/webhook"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

type Options struct {
	DB   *db.DB
	Auth *auth.Auth
	// School is Penlumen School's API, and Sync keeps Exams' copy of the
	// school in step with it. Both nil when Exams runs on its own.
	School  *sms.Client
	Sync    *schoolsync.Syncer
	BaseURL string
	// PortalURL is Penlumen School's web app, linked from the header.
	PortalURL string
	// WebhookSecret verifies Penlumen School's webhooks.
	WebhookSecret string
	// Location is the school's time zone.
	Location *time.Location
	// Now is the clock; tests replace it. Defaults to time.Now.
	Now func() time.Time
	// Settings lets the setup and Settings pages change the settings file
	// and restart with it. Nil: those pages can't change settings.
	Settings *Settings
	// CACertPEM is Exams' own certificate authority, which student computers
	// install (the /certificate page); HTTPSPort is where https:// is served.
	// Both empty when https:// is off.
	CACertPEM []byte
	HTTPSPort string
}

type Server struct {
	db        *db.DB
	store     *store.Store
	auth      *auth.Auth
	school    *sms.Client
	sync      *schoolsync.Syncer
	dir       *directory.Directory
	logins    *loginLimiter
	hooks     *webhook.Handler
	origin    string
	portalURL string
	loc       *time.Location
	now       func() time.Time
	pages     map[string]*template.Template
	settings  *Settings
	caCert    []byte
	httpsPort string
	updates   updateState
	live      liveFrames
}

func New(o Options) *Server {
	s := &Server{
		db:        o.DB,
		store:     store.New(o.DB),
		auth:      o.Auth,
		school:    o.School,
		sync:      o.Sync,
		logins:    newLoginLimiter(),
		portalURL: o.PortalURL,
		loc:       o.Location,
		now:       o.Now,
		settings:  o.Settings,
		caCert:    o.CACertPEM,
		httpsPort: o.HTTPSPort,
	}
	s.dir = directory.New(s.store, func() {
		if s.sync != nil {
			s.sync.Now()
		}
	})
	if s.auth != nil {
		s.auth.OnSignIn = s.recordPortalSignIn
		s.auth.OnSession = s.store.StartSession
	}
	if s.loc == nil {
		s.loc = time.UTC
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.hooks = &webhook.Handler{Secret: o.WebhookSecret, Cache: s.dir}
	if u, err := url.Parse(o.BaseURL); err == nil {
		s.origin = u.Scheme + "://" + u.Host
	}
	s.pages = parsePages(s.funcs())
	return s
}

// parsePages gives each page its own template set (layout.html plus the
// page), so pages can't clash over block names.
func parsePages(funcs template.FuncMap) map[string]*template.Template {
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		panic(err)
	}
	pages := map[string]*template.Template{}
	for _, e := range entries {
		if e.Name() == "layout.html" {
			continue
		}
		pages[e.Name()] = template.Must(template.New(e.Name()).Funcs(funcs).
			ParseFS(templateFS, "templates/layout.html", "templates/"+e.Name()))
	}
	return pages
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	mux.HandleFunc("GET /healthz", s.health)
	// Exams' certificate, for student computers to trust its https:// address.
	mux.HandleFunc("GET /certificate", s.certificatePage)
	mux.HandleFunc("GET /certificate/exams-ca.crt", s.certificateFile)
	mux.Handle("POST /webhooks/aes", s.hooks)
	// The address before Exams was renamed from AMS to AES: schools set it as
	// their webhook in Penlumen School, so it keeps working.
	mux.Handle("POST /webhooks/ams", s.hooks)

	// Signing in: an Exams password (staff) or PIN (students), or through
	// Penlumen School when it's set up. A new stand-alone install asks for
	// its first administrator.
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("GET /login/portal", s.auth.Login)
	mux.HandleFunc("GET /auth/callback", s.auth.Callback)
	mux.HandleFunc("POST /logout", s.auth.Logout)
	mux.HandleFunc("GET /setup", s.setupPage)
	mux.HandleFunc("POST /setup", s.setup)
	mux.HandleFunc("POST /setup/connect", s.setupConnect)
	mux.HandleFunc("POST /setup/test", s.setupTest)

	// Administrators: the settings file (address, time zone, Penlumen School).
	mux.HandleFunc("GET /settings", s.admin(s.settingsPage))
	mux.HandleFunc("POST /settings", s.admin(s.saveSettings))
	mux.HandleFunc("POST /settings/test", s.admin(s.testSettings))
	mux.HandleFunc("POST /settings/updates/check", s.admin(s.checkForUpdate))
	mux.HandleFunc("POST /settings/updates/install", s.admin(s.installUpdate))

	// Administrators: students, staff, classes and terms.
	mux.HandleFunc("GET /people", s.admin(s.peoplePage))
	mux.HandleFunc("GET /people/new", s.admin(s.personForm))
	mux.HandleFunc("POST /people", s.admin(s.savePerson))
	mux.HandleFunc("GET /people/{id}", s.admin(s.personForm))
	mux.HandleFunc("POST /people/{id}", s.admin(s.savePerson))
	mux.HandleFunc("POST /people/{id}/password", s.admin(s.setPassword))
	mux.HandleFunc("POST /people/pins", s.admin(s.setPins))
	mux.HandleFunc("GET /people/export", s.admin(s.exportPeople))
	mux.HandleFunc("POST /people/import", s.admin(s.importPeople))
	mux.HandleFunc("POST /people/passwords", s.admin(s.setPasswords))
	mux.HandleFunc("POST /people/{id}/delete", s.admin(s.removePerson))
	mux.HandleFunc("POST /people/delete", s.admin(s.removePeople))
	mux.HandleFunc("POST /classes", s.admin(s.saveClass))
	mux.HandleFunc("POST /classes/{id}/delete", s.admin(s.removeClass))
	mux.HandleFunc("POST /classes/{id}/teachers", s.admin(s.saveClassTeachers))
	mux.HandleFunc("POST /terms", s.admin(s.saveTerm))
	mux.HandleFunc("POST /terms/{id}/delete", s.admin(s.removeTerm))
	mux.HandleFunc("POST /sync", s.admin(s.syncNow))

	mux.HandleFunc("GET /{$}", s.home)

	// Safe Exam Browser: an exam's settings file, and where SEB closes.
	mux.HandleFunc("GET /seb/quit", s.sebQuit)
	mux.HandleFunc("GET /seb/{file}", s.sebConfig)

	// Teachers and administrators: building assessments.
	mux.HandleFunc("GET /assessments/new", s.staff(s.newAssessment))
	mux.HandleFunc("POST /assessments", s.staff(s.createAssessment))
	mux.HandleFunc("GET /assessments/{id}", s.staff(s.editAssessment))
	mux.HandleFunc("GET /assessments/{id}/details", s.staff(s.detailsForm))
	mux.HandleFunc("POST /assessments/{id}/details", s.staff(s.saveDetails))
	mux.HandleFunc("POST /assessments/{id}/questions", s.staff(s.addQuestion))
	mux.HandleFunc("POST /assessments/{id}/questions/{qid}", s.staff(s.updateQuestion))
	mux.HandleFunc("POST /assessments/{id}/theory-answer", s.staff(s.setTheoryAnswer))
	mux.HandleFunc("POST /assessments/{id}/groups/{gid}/answer", s.staff(s.setGroupAnswer))
	mux.HandleFunc("POST /assessments/{id}/groups/{gid}/move", s.staff(s.moveGroup))
	mux.HandleFunc("POST /assessments/{id}/questions/{qid}/delete", s.staff(s.deleteQuestion))
	mux.HandleFunc("POST /assessments/{id}/groups", s.staff(s.addGroup))
	mux.HandleFunc("POST /assessments/{id}/groups/{gid}", s.staff(s.updateGroup))
	mux.HandleFunc("POST /assessments/{id}/groups/{gid}/delete", s.staff(s.deleteGroup))
	mux.HandleFunc("POST /assessments/{id}/images", s.staff(s.uploadQuestionImage))
	mux.HandleFunc("POST /assessments/{id}/status", s.staff(s.changeStatus))
	mux.HandleFunc("POST /assessments/{id}/delete", s.staff(s.deleteAssessment))
	mux.HandleFunc("POST /assessments/{id}/import", s.staff(s.importQuestions))
	mux.HandleFunc("GET /assessments/{id}/questions.csv", s.staff(s.exportQuestions))
	// Written (paper) assessments: scores and marked scripts, per student.
	mux.HandleFunc("GET /assessments/{id}/paper", s.staff(s.paperPage))
	mux.HandleFunc("POST /assessments/{id}/paper", s.staff(s.savePaper))
	mux.HandleFunc("POST /assessments/{id}/paper/pages/{page}/delete", s.staff(s.deletePaperPage))
	mux.HandleFunc("POST /assessments/{id}/paper/{attempt}/delete", s.staff(s.removePaperStudent))
	mux.HandleFunc("GET /assessments/{id}/submissions", s.staff(s.submissions))
	mux.HandleFunc("GET /assessments/{id}/submissions.csv", s.staff(s.exportSubmissions))
	// Old links from before Results was renamed Submissions.
	mux.HandleFunc("GET /assessments/{id}/results", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/assessments/"+r.PathValue("id")+"/submissions", http.StatusMovedPermanently)
	})
	mux.HandleFunc("POST /assessments/{id}/publish", s.staff(s.publish))
	mux.HandleFunc("POST /assessments/{id}/attempts/{attempt}/{action}", s.staff(s.changeAttempt))

	// Teachers: running and marking.
	mux.HandleFunc("GET /monitor", s.staff(s.monitorList))
	mux.HandleFunc("GET /monitor/{id}", s.staff(s.monitor))
	mux.HandleFunc("GET /monitor/{id}/live", s.staff(s.monitorLive))
	mux.HandleFunc("POST /monitor/{id}/time", s.staff(s.addTime))
	mux.HandleFunc("GET /monitor/{id}/students/{attempt}", s.staff(s.evidence))
	mux.HandleFunc("GET /snapshots/{id}", s.staff(s.snapshotImage))
	mux.HandleFunc("GET /recordings/{id}", s.staff(s.recordingMedia))
	mux.HandleFunc("GET /monitor/{id}/students/{attempt}/view/{source}", s.staff(s.liveFrame))
	mux.HandleFunc("GET /monitor/{id}/students/{attempt}/live", s.staff(s.evidenceLive))
	mux.HandleFunc("POST /monitor/{id}/students/{attempt}/delete", s.staff(s.deleteEvidence))
	mux.HandleFunc("POST /evidence/{kind}/{item}/delete", s.staff(s.deleteEvidenceItem))
	mux.HandleFunc("GET /marking", s.staff(s.markingList))
	mux.HandleFunc("GET /marking/{id}", s.staff(s.marking))
	mux.HandleFunc("POST /marking/{id}/{attempt}", s.staff(s.saveMarks))
	mux.HandleFunc("GET /reports", s.staff(s.reportsList))
	mux.HandleFunc("GET /reports/{id}", s.staff(s.report))

	mux.HandleFunc("GET /questions-template.csv", s.staff(s.csvTemplate))

	// Students.
	mux.HandleFunc("GET /take/{id}", s.student(s.takeAssessment))
	mux.HandleFunc("POST /take/{id}/start", s.student(s.startAttempt))
	mux.HandleFunc("POST /attempts/{id}/answers", s.student(s.saveAnswer))
	mux.HandleFunc("POST /attempts/{id}/ping", s.student(s.ping))
	mux.HandleFunc("POST /attempts/{id}/snapshot", s.student(s.snapshot))
	mux.HandleFunc("POST /attempts/{id}/recording", s.student(s.recording))
	mux.HandleFunc("POST /attempts/{id}/live", s.student(s.liveUpload))
	mux.HandleFunc("POST /attempts/{id}/images", s.student(s.uploadAnswerImage))
	mux.HandleFunc("GET /images/{id}", s.requireUser(false, func(*auth.User) bool { return true }, s.image))
	mux.HandleFunc("POST /attempts/{id}/submit", s.student(s.submitAttempt))

	return s.sameOrigin(logRequests(mux))
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.PingContext(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok"))
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	user := s.currentUser(r)
	switch {
	case user == nil:
		s.loginPage(w, r)
	case user.IsStudent():
		s.studentHome(w, r, user)
	default:
		s.staffHome(w, r, user)
	}
}

// ---------- Guards ----------

type handler func(w http.ResponseWriter, r *http.Request, user *auth.User)

func (s *Server) staff(h handler) http.HandlerFunc {
	return s.requireUser(true, func(u *auth.User) bool { return u.IsStaff() }, h)
}

func (s *Server) admin(h handler) http.HandlerFunc {
	return s.requireUser(true, func(u *auth.User) bool { return u.IsAdmin() }, h)
}

func (s *Server) student(h handler) http.HandlerFunc {
	return s.requireUser(false, func(u *auth.User) bool { return u.IsStudent() }, h)
}

// requireUser lets through people allowed to see a page; others signed out
// go to sign in, on the Staff tab for staff pages (staffPage).
func (s *Server) requireUser(staffPage bool, allowed func(*auth.User) bool, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := s.currentUser(r)
		if user == nil {
			if r.Method == http.MethodGet {
				as := ""
				if staffPage {
					as = "as=staff&"
				}
				if s.signedInElsewhere(r) {
					as += "ended=elsewhere&"
				}
				http.Redirect(w, r, "/login?"+as+"return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
				return
			}
			if s.signedInElsewhere(r) {
				s.fail(w, r, http.StatusUnauthorized, "Your account signed in on another computer, so you've been signed out here. Only one sign-in at a time is allowed.")
				return
			}
			s.fail(w, r, http.StatusUnauthorized, "You've been signed out. Sign in again and retry.")
			return
		}
		if !allowed(user) {
			s.fail(w, r, http.StatusForbidden, "This page isn't for your account.")
			return
		}
		h(w, r, user)
	}
}

// sameOrigin refuses form posts and saves sent from other sites. Session
// cookies are SameSite=Lax as well; this is a second line of defence.
// Webhooks come from a server, with no Origin header, and are signed.
func (s *Server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" && o != s.origin && !sameHost(o, r) {
				http.Error(w, "Cross-site request refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sameHost is true when a request's Origin is the address it was sent to:
// Exams opened by another address than AMS_BASE_URL, such as the school
// server's network address (http://192.168.0.10:8080) or localhost.
func sameHost(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// originFor is the address this request reached Exams at: the configured
// one, or the one the browser used when it isn't behind a proxy (e.g. the
// school server's network address).
func (s *Server) originFor(r *http.Request) string {
	if r.Host == "" || r.Header.Get("X-Forwarded-Host") != "" {
		return s.origin
	}
	u, err := url.Parse(s.origin)
	if err != nil || strings.EqualFold(u.Host, r.Host) {
		return s.origin
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// ---------- Rendering ----------

// pageData adds what every page needs: the user, the school's name and its
// colours, and the teacher menu's current entry.
func (s *Server) pageData(r *http.Request, data map[string]any) map[string]any {
	if data == nil {
		data = map[string]any{}
	}
	data["User"] = s.currentUser(r)
	data["PortalURL"] = s.portalURL
	if u, _ := data["User"].(*auth.User); u != nil && u.IsAdmin() {
		if st := s.updateStatus(); st.Available {
			data["UpdateAvailable"] = true
			data["UpdateVersion"] = st.Latest.Version
		}
	}
	if u, _ := data["User"].(*auth.User); u != nil && !u.IsStudent() {
		// The numbers on the menu: exams open now, scripts to mark and
		// results waiting to go to Penlumen School.
		if c, err := s.store.Counts(r.Context(), u.SchoolUUID, u.BranchUUIDs, s.now()); err == nil {
			if s.school == nil {
				c.Unsent = 0 // nowhere to send them
			}
			data["MenuCounts"] = c
		} else {
			slog.Warn("menu counts", "error", err)
		}
	}
	if _, ok := data["Section"]; !ok {
		data["Section"] = "exams"
	}
	{ // the school's name, signed in or not
		if school, err := s.dir.School(r.Context()); err == nil {
			data["SchoolName"] = school.Name
		}
	}
	return data
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page string, data map[string]any) {
	s.renderBlock(w, r, status, page, page, data)
}

// renderBlock renders one named template from a page's set (the live
// monitor refreshes just its table this way).
func (s *Server) renderBlock(w http.ResponseWriter, r *http.Request, status int, page, block string, data map[string]any) {
	t, ok := s.pages[page]
	if !ok {
		panic("no page " + page)
	}
	data = s.pageData(r, data)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, block, data); err != nil {
		slog.Error("render", "page", page, "block", block, "error", err)
	}
}

// fail shows a friendly error page (or JSON to the exam screen's saves).
func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":%q}`, message)
		return
	}
	s.render(w, r, status, "error.html", map[string]any{"Status": status, "Message": message})
}

// failErr turns a store or Penlumen School error into a page.
func (s *Server) failErr(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *sms.APIError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "That doesn't exist, or was deleted.")
	case errors.Is(err, store.ErrStatus):
		s.fail(w, r, http.StatusConflict, "That can't be changed now. Reload the page to see where things stand.")
	case errors.Is(err, store.ErrClosed):
		s.fail(w, r, http.StatusConflict, "Time is up, or this was already submitted.")
	case errors.As(err, &apiErr):
		slog.Warn("penlumen school", "status", apiErr.Status, "message", apiErr.Message)
		s.fail(w, r, http.StatusBadGateway, "Penlumen School said: "+apiErr.Message)
	default:
		slog.Error("request failed", "path", r.URL.Path, "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong. Try again; if it keeps happening, tell your administrator.")
	}
}

// back redirects to path with a message shown at the top of the page.
func back(w http.ResponseWriter, r *http.Request, path, notice string) {
	if notice != "" {
		path, frag, _ := strings.Cut(path, "#")
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + "notice=" + url.QueryEscape(notice)
		if frag != "" {
			path += "#" + frag
		}
		http.Redirect(w, r, path, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		// when: "Mon 24 Nov, 09:00" in the school's time zone.
		"when": func(t time.Time) string { return t.In(s.loc).Format("Mon 2 Jan, 15:04") },
		// clock: "09:00".
		"clock": func(t time.Time) string { return t.In(s.loc).Format("15:04") },
		// formTime: the value a datetime-local input wants.
		"formTime": func(t time.Time) string { return t.In(s.loc).Format(formTime) },
		// num: 3 not 3.00, 2.5 stays 2.5.
		"num": func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) },
		"inc": func(i int) int { return i + 1 },
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
		// "Answer any N" choices for n questions: 1 to n-1.
		"choices": answerChoices,
		"pct":     func(part, whole float64) int { return percent(part, whole) },
		"pctOf":   func(part, whole int) int { return percent(float64(part), float64(whole)) },
		"letter": func(i int) string {
			if i < 0 || i > 25 {
				return "?"
			}
			return string(rune('A' + i))
		},
		"kindName": kindName,
		// rich shows formatted text (questions, written answers), cleaned again
		// on the way out; plain is its words only, for one-line summaries.
		"rich":  func(s string) template.HTML { return template.HTML(richtext.Sanitize(s)) },
		"plain": richtext.ToText,
		"deref": func(p *int) int {
			if p == nil {
				return -1
			}
			return *p
		},
		"deref2": func(p *float64) float64 {
			if p == nil {
				return 0
			}
			return *p
		},
		// score: how well a class did on a question, 0 to 100.
		"score": score,
		// themeCSS: the school's brand colours. Each school runs its own app,
		// so one theme serves every page; the directory caches it.
		"themeCSS": func() template.CSS {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if school, err := s.dir.School(ctx); err == nil && school.Theme != nil {
				return themeCSS(school.Theme.Primary)
			}
			return themeCSS(DefaultPrimary)
		},
		"isRight": func(q store.Question, option int) bool {
			return q.Answer != nil && *q.Answer == option
		},
		"initials": initials,
		"firstLetter": func(name string) string {
			for _, r := range strings.TrimSpace(name) {
				return strings.ToUpper(string(r))
			}
			return "?"
		},
		"firstName": firstName,
		"greeting": func() string {
			switch h := s.now().In(s.loc).Hour(); {
			case h < 12:
				return "Good morning"
			case h < 17:
				return "Good afternoon"
			}
			return "Good evening"
		},
		"today": func() string { return s.now().In(s.loc).Format("Monday 2 January 2006") },
		// dict: named arguments for a template, (dict "Name" "x" "On" true).
		"list":     func(v ...string) []string { return v },
		"title":    func(s string) string { return strings.ToUpper(s[:1]) + s[1:] },
		"upper":    strings.ToUpper,
		"lower":    strings.ToLower,
		"join":     strings.Join,
		"contains": contains,
		"dict": func(pairs ...any) (map[string]any, error) {
			if len(pairs)%2 != 0 {
				return nil, fmt.Errorf("dict needs pairs, got %d values", len(pairs))
			}
			m := map[string]any{}
			for i := 0; i < len(pairs); i += 2 {
				key, ok := pairs[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict key %v isn't text", pairs[i])
				}
				m[key] = pairs[i+1]
			}
			return m, nil
		},
	}
}

func percent(part, whole float64) int {
	if whole <= 0 {
		return 0
	}
	p := int(part/whole*100 + 0.5)
	return max(0, min(100, p))
}

func kindName(kind string) string {
	switch kind {
	case "ca":
		return "Assessment"
	case "exam":
		return "Examination"
	case "both":
		return "CA + Examination"
	}
	return kind
}

func initials(name string) string {
	var out []rune
	for _, word := range strings.Fields(name) {
		for _, r := range word {
			out = append(out, r)
			break
		}
		if len(out) == 2 {
			break
		}
	}
	return strings.ToUpper(string(out))
}

func firstName(name string) string {
	if f := strings.Fields(name); len(f) > 0 {
		return f[0]
	}
	return ""
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Debug("request", "method", r.Method, "path", r.URL.Path, "took", time.Since(start))
	})
}

// contains reports whether list has v.
func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
