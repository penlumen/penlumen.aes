package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/marking"
	"github.com/penlumen/penlumen.aes/internal/richtext"
	"github.com/penlumen/penlumen.aes/internal/seb"
	"github.com/penlumen/penlumen.aes/internal/store"
)

// MaxAnswer is the longest written answer kept, in characters (not
// counting formatting), and MaxAnswerHTML its longest formatted text.
const (
	MaxAnswer     = 20000
	MaxAnswerHTML = 100000
)

type studentRow struct {
	store.Assessment
	Window  string
	Attempt *store.Attempt
}

func (s *Server) studentHome(w http.ResponseWriter, r *http.Request, user *auth.User) {
	if user.Class == nil {
		s.render(w, r, http.StatusOK, "student_home.html", map[string]any{"NoClass": true})
		return
	}
	list, err := s.store.AssessmentsForClass(r.Context(), user.SchoolUUID, user.Class.UUID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	attempts, err := s.store.AttemptsForStudent(r.Context(), user.Sub)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	now := s.now()
	var open, upcoming, done []studentRow
	for _, a := range list {
		row := studentRow{Assessment: a, Window: a.Window(now)}
		if at, ok := attempts[a.ID]; ok {
			row.Attempt = &at
		}
		// Written (paper) assessments appear only once marked, and only when
		// teachers let students see their script.
		if a.Written() && (!a.Settings.ShowScripts || row.Attempt == nil || row.Attempt.Score == nil) {
			continue
		}
		switch {
		case row.Attempt != nil && !row.Attempt.Open(now):
			done = append(done, row)
		case row.Window == "open":
			open = append(open, row)
		case row.Window == "upcoming":
			upcoming = append(upcoming, row)
		default:
			done = append(done, row)
		}
	}
	s.render(w, r, http.StatusOK, "student_home.html", map[string]any{
		"Open": open, "Upcoming": upcoming, "Done": done,
	})
}

// loadForStudent loads the assessment in the path if it's set for the
// student's class and not a draft.
func (s *Server) loadForStudent(w http.ResponseWriter, r *http.Request, user *auth.User, id string) (store.Assessment, bool) {
	a, err := s.store.Assessment(r.Context(), id)
	if err == nil && (a.SchoolUUID != user.SchoolUUID || a.Status == "draft" ||
		user.Class == nil || a.ClassUUID != user.Class.UUID) {
		err = store.ErrNotFound
	}
	if err != nil {
		s.failErr(w, r, err)
		return a, false
	}
	return a, true
}

// sebOK lets the request through if the exam doesn't need Safe Exam
// Browser, or it comes from SEB. Otherwise it answers: a page telling the
// student to open the exam in SEB, or an error for the exam screen's saves.
func (s *Server) sebOK(w http.ResponseWriter, r *http.Request, a store.Assessment) bool {
	if !a.Settings.RequireSEB || seb.Check(r, s.originFor(r)+r.URL.RequestURI(), a.Settings.SEBConfigKeys) {
		return true
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		s.fail(w, r, http.StatusForbidden, "This exam must be taken in Safe Exam Browser.")
		return false
	}
	s.render(w, r, http.StatusForbidden, "seb_required.html", map[string]any{
		"A": a,
		// html/template blocks link schemes it doesn't know (seb://); this one
		// is built here from the app's own address, so it's safe.
		"LaunchURL":   template.URL(seb.LaunchURL(s.originFor(r) + "/seb/" + a.ID + ".seb")),
		"DownloadURL": seb.DownloadURL,
		"GitHubURL":   seb.GitHubURL,
	})
	return false
}

// sebFileName is what the general SEB settings file is saved as: the
// school's name, e.g. "Penlumen Demo School.seb".
func (s *Server) sebFileName(r *http.Request) string {
	name := ""
	if school, err := s.dir.School(r.Context()); err == nil {
		name = strings.TrimSpace(unsafeFileChars.ReplaceAllString(school.Name, " "))
		name = strings.Join(strings.Fields(name), " ")
	}
	if name == "" {
		name = "Exams"
	}
	return name + ".seb"
}

// unsafeFileChars can't be in a file name on Windows or Mac.
var unsafeFileChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

// sebOrigin reads the address typed for the general SEB file, e.g.
// "192.168.1.20:8080" or "https://exams.school.ng", down to its scheme and
// host.
func sebOrigin(addr string) (string, bool) {
	addr = strings.TrimSpace(addr)
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// sebGeneral is what pages show about the general SEB settings file: where
// to download it, the name it's saved as, the link that opens it in SEB, and
// where to get SEB.
func (s *Server) sebGeneral(r *http.Request) map[string]any {
	file := "/seb/" + seb.GeneralFile
	return map[string]any{
		"File":    file,
		"SaveAs":  s.sebFileName(r),
		"Address": s.originFor(r),
		// Built here from the app's own address (html/template blocks seb://).
		"Launch":   template.URL(seb.LaunchURL(s.originFor(r) + file)),
		"Download": seb.DownloadURL,
		"GitHub":   seb.GitHubURL,
	}
}

// sebConfig is the exam's Safe Exam Browser settings file. SEB downloads it
// itself (without the student's sign-in), so it holds nothing private: just
// where the exam starts and how to leave.
func (s *Server) sebConfig(w http.ResponseWriter, r *http.Request) {
	origin := s.originFor(r)
	if r.PathValue("file") == seb.GeneralFile {
		// Any exam: SEB opens the sign-in page. Camera and microphone are
		// allowed, for exams that monitor them. An administrator downloading
		// it from Settings says which address students use; anyone else gets
		// the address it was downloaded from.
		if addr := r.URL.Query().Get("url"); addr != "" {
			if u := s.currentUser(r); u == nil || !u.IsAdmin() {
				s.fail(w, r, http.StatusForbidden, "Only an administrator can choose the address in the Safe Exam Browser file.")
				return
			}
			o, ok := sebOrigin(addr)
			if !ok {
				s.fail(w, r, http.StatusBadRequest, "That isn't a web address. Type the address students open Exams at, e.g. http://192.168.1.20:8080.")
				return
			}
			origin = o
		}
		w.Header().Set("Content-Type", "application/seb")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": s.sebFileName(r)}))
		w.Write(seb.Config(origin+"/login", origin+"/seb/quit", true))
		return
	}
	id := strings.TrimSuffix(r.PathValue("file"), ".seb")
	a, err := s.store.Assessment(r.Context(), id)
	if err != nil || !a.Settings.RequireSEB || a.Status == "draft" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/seb")
	w.Header().Set("Content-Disposition", `attachment; filename="`+slug(a.Subject+" "+a.Title)+`.seb"`)
	w.Write(seb.Config(origin+"/take/"+a.ID, origin+"/seb/quit", a.Settings.Proctoring))
}

// sebQuit is where SEB is sent to close once the student has finished.
func (s *Server) sebQuit(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "seb_quit.html", nil)
}

// takeAssessment shows whatever fits: the start page, the exam, or the
// finished page.
func (s *Server) takeAssessment(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStudent(w, r, user, r.PathValue("id"))
	if !ok || !s.sebOK(w, r, a) {
		return
	}
	now := s.now()
	at, err := s.store.AttemptFor(r.Context(), a.ID, user.Sub)
	if a.Written() {
		s.paperScript(w, r, a, at, err)
		return
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		data := map[string]any{"A": a, "Window": a.Window(now)}
		if r.URL.Query().Get("rules") == "1" {
			data["Notice"] = "Tick that you've read the rules, then start."
		}
		s.render(w, r, http.StatusOK, "take_start.html", data)
		return
	case err != nil:
		s.failErr(w, r, err)
		return
	}

	if !at.Open(now) {
		if at.Status == "in_progress" {
			if err := s.finishAttempt(r.Context(), at, "expired"); err != nil {
				s.failErr(w, r, err)
				return
			}
			if at, err = s.store.Attempt(r.Context(), at.ID); err != nil {
				s.failErr(w, r, err)
				return
			}
		}
		data := map[string]any{"A": a, "Attempt": at}
		if a.Settings.ShowScore && at.Score != nil {
			unmarked, _ := s.store.Unmarked(r.Context(), a.ID)
			if unmarked == 0 {
				data["Score"] = *at.Score
			}
		}
		s.render(w, r, http.StatusOK, "take_done.html", data)
		return
	}
	// A monitored exam in progress: coming back to it (a reload, a crash, or
	// from My exams) goes through the start page again, to share the camera,
	// microphone and screen. Continue on it brings them here ("shared").
	if a.Settings.Proctoring && r.URL.Query().Get("shared") != "1" {
		s.render(w, r, http.StatusOK, "take_start.html", map[string]any{
			"A": a, "Window": "open", "Attempt": at, "Resume": true,
		})
		return
	}
	s.renderExam(w, r, a, at)
}

type examQuestion struct {
	store.Question
	Number  int    // place in the exam (1 to all), for links and the navigator
	Display int    // its number as shown: objective from 1 through the section; theory from 1, and from 1 again in each group
	Of      int    // how many it's numbered among: the objective section, or a theory group's questions, or theory's outside groups
	Section string // A or B
	Chosen  int    // -1 when not answered
	Text    string
	Flagged bool
	// Group is the group it's in, with its description.
	Group *store.Group
	// GroupFirst, GroupLast and GroupSize: its group's question numbers and
	// how many questions it has (when it's in a group).
	GroupFirst, GroupLast, GroupSize int
	// SectionStart: the first question of its section, which shows the
	// section's instruction.
	SectionStart bool
}

// navBlock is a run of the navigator's question buttons: the questions
// outside groups, or one group's (with its name).
type navBlock struct {
	Group     *store.Group
	Questions []examQuestion
}

// examInstruction is sectionInstruction for a section on the exam page.
func examInstruction(blocks []navBlock, sectionAny int) string {
	var runs []instructionRun
	total := 0
	for _, b := range blocks {
		r := instructionRun{Group: b.Group, Count: len(b.Questions)}
		if len(b.Questions) > 0 {
			r.First, r.Last = b.Questions[0].Display, b.Questions[len(b.Questions)-1].Display
		}
		runs = append(runs, r)
		total += len(b.Questions)
	}
	return sectionInstruction(runs, sectionAny, total)
}

// navBlocks splits a section's questions into the navigator's runs.
func navBlocks(list []examQuestion, kind string) []navBlock {
	var out []navBlock
	for _, q := range list {
		if q.Kind != kind {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Group == q.Group {
			out[n-1].Questions = append(out[n-1].Questions, q)
			continue
		}
		out = append(out, navBlock{Group: q.Group, Questions: []examQuestion{q}})
	}
	return out
}

// questionOrder is the order a student gets the questions in: as set, or
// shuffled. Shuffling happens inside groups, never across them: a group
// stays where the teacher put it, with its questions shuffled among
// themselves (so they still follow its description). Questions outside
// groups are shuffled among the places outside groups, objective and
// theory each among their own.
func questionOrder(questions []store.Question, shuffle bool) []string {
	var units [][]string
	at := map[string]int{}
	for _, q := range questions {
		if q.GroupID != "" {
			if i, ok := at[q.GroupID]; ok {
				units[i] = append(units[i], q.ID)
				continue
			}
			at[q.GroupID] = len(units)
		}
		units = append(units, []string{q.ID})
	}
	if shuffle {
		grouped := map[int]bool{}
		for _, i := range at {
			grouped[i] = true
		}
		kindOf := map[string]string{}
		for _, q := range questions {
			kindOf[q.ID] = q.Kind
		}
		loose := map[string][]int{} // places of questions outside groups, by kind
		for i, u := range units {
			if grouped[i] {
				rand.Shuffle(len(u), func(a, b int) { u[a], u[b] = u[b], u[a] })
			} else {
				k := kindOf[u[0]]
				loose[k] = append(loose[k], i)
			}
		}
		for _, places := range loose {
			rand.Shuffle(len(places), func(a, b int) {
				units[places[a]], units[places[b]] = units[places[b]], units[places[a]]
			})
		}
	}
	var order []string
	for _, u := range units {
		order = append(order, u...)
	}
	return order
}

func (s *Server) renderExam(w http.ResponseWriter, r *http.Request, a store.Assessment, at store.Attempt) {
	questions, err := s.store.Questions(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	responses, err := s.store.Responses(r.Context(), at.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	byID := map[string]store.Question{}
	for _, q := range questions {
		q.Answer, q.Guide = nil, "" // never send the answer key to the browser
		byID[q.ID] = q
	}
	groups, err := s.store.Groups(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	groupByID := map[string]*store.Group{}
	for i := range groups {
		groupByID[groups[i].ID] = &groups[i]
	}
	// The objective section first, then theory, each in the student's
	// order.
	var list []examQuestion
	for _, kind := range []string{"objective", "theory"} {
		for _, id := range at.QuestionOrder {
			q, ok := byID[id]
			if !ok || q.Kind != kind {
				continue // deleted after the student started, or the other section
			}
			eq := examQuestion{Question: q, Number: len(list) + 1, Section: "A", Chosen: -1, Group: groupByID[q.GroupID]}
			if q.IsTheory() {
				eq.Section = "B"
			}
			if resp, ok := responses[id]; ok {
				eq.Flagged = resp.Flagged
				if resp.Answer != nil {
					eq.Chosen = *resp.Answer
				}
				if resp.Text != nil {
					eq.Text = *resp.Text
				}
			}
			list = append(list, eq)
		}
	}
	// Numbered as shown: objective from 1 straight through the section;
	// theory from 1, and each theory group from 1 again.
	ordered := make([]store.Question, len(list))
	for i, q := range list {
		ordered[i] = q.Question
	}
	numbersOf := func(q store.Question) string {
		if q.IsTheory() {
			return q.GroupID + "|theory"
		}
		return "|objective"
	}
	numbers, of := questionNumbers(ordered), map[string]int{}
	type span struct{ first, last, size int }
	spans := map[string]*span{}
	for _, q := range list {
		of[numbersOf(q.Question)]++
	}
	for i := range list {
		q := &list[i]
		q.Display, q.Of = numbers[q.ID], of[numbersOf(q.Question)]
		if q.GroupID == "" {
			continue
		}
		sp, ok := spans[q.GroupID]
		if !ok {
			sp = &span{first: q.Display}
			spans[q.GroupID] = sp
		}
		sp.last, sp.size = q.Display, sp.size+1
	}
	for i := range list {
		if sp, ok := spans[list[i].GroupID]; ok {
			list[i].GroupFirst, list[i].GroupLast, list[i].GroupSize = sp.first, sp.last, sp.size
		}
	}
	var objective, theory int
	for _, q := range list {
		if q.IsTheory() {
			theory++
		} else {
			objective++
		}
	}
	navObj, navTheory := navBlocks(list, "objective"), navBlocks(list, "theory")
	for i := range list {
		list[i].SectionStart = i == 0 || list[i-1].Kind != list[i].Kind
	}
	secondsLeft := max(int(at.Deadline.Sub(s.now()).Seconds()), 0)
	monitored := false
	if a.Settings.Proctoring {
		if monitored, err = s.store.HasEvent(r.Context(), at.ID, "monitoring_on"); err != nil {
			s.failErr(w, r, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, "take_exam.html", map[string]any{
		"A":            a,
		"Attempt":      at,
		"Questions":    list,
		"NavObjective": navObj,
		"NavTheory":    navTheory,
		// What each section tells students to answer, from its groups.
		"ObjectiveInstruction": examInstruction(navObj, 0),
		"TheoryInstruction":    examInstruction(navTheory, a.TheoryAnswer),
		"Objective":            objective,
		"Theory":               theory,
		"SecondsLeft":          secondsLeft,
		"Monitored":            monitored,
	})
}

func (s *Server) startAttempt(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStudent(w, r, user, r.PathValue("id"))
	if !ok || !s.sebOK(w, r, a) {
		return
	}
	here := "/take/" + a.ID
	now := s.now()
	// A monitored exam goes to the exam itself: the camera, microphone and
	// screen were shared on the start page.
	exam := here
	if a.Settings.Proctoring {
		exam = here + "?shared=1"
	}
	if a.Written() {
		http.Redirect(w, r, here, http.StatusSeeOther)
		return
	}
	// Continuing one already started (no rules to tick, and it may run past
	// the closing time if the invigilator added time).
	if at, err := s.store.AttemptFor(r.Context(), a.ID, user.Sub); err == nil {
		if !at.Open(now) {
			exam = here
		}
		http.Redirect(w, r, exam, http.StatusSeeOther)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		s.failErr(w, r, err)
		return
	}
	if a.Window(now) != "open" {
		http.Redirect(w, r, here, http.StatusSeeOther)
		return
	}
	if r.PostFormValue("agree") != "on" {
		http.Redirect(w, r, here+"?rules=1", http.StatusSeeOther)
		return
	}
	questions, err := s.store.Questions(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	order := questionOrder(questions, a.Settings.ShuffleQuestions)
	deadline := now.Add(time.Duration(a.DurationMinutes) * time.Minute)
	if a.ClosesAt.Before(deadline) {
		deadline = a.ClosesAt
	}
	_, err = s.store.StartAttempt(r.Context(), store.Attempt{
		AssessmentID:  a.ID,
		StudentUUID:   user.Sub,
		StudentName:   user.Name,
		RegNumber:     user.RegNumber,
		ClassUUID:     user.Class.UUID,
		Deadline:      deadline,
		QuestionOrder: order,
	})
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	http.Redirect(w, r, exam, http.StatusSeeOther)
}

// loadAttempt loads the student's own attempt from the path.
func (s *Server) loadAttempt(w http.ResponseWriter, r *http.Request, user *auth.User) (store.Attempt, bool) {
	at, err := s.store.Attempt(r.Context(), r.PathValue("id"))
	if err == nil && at.StudentUUID != user.Sub {
		err = store.ErrNotFound
	}
	if err != nil {
		s.failErr(w, r, err)
		return at, false
	}
	// Saves and submits need Safe Exam Browser too, if the exam does.
	a, err := s.store.Assessment(r.Context(), at.AssessmentID)
	if err != nil {
		s.failErr(w, r, err)
		return at, false
	}
	return at, s.sebOK(w, r, a)
}

// saveAnswer is the exam screen's autosave: one answer as JSON, either a
// chosen option or written text.
func (s *Server) saveAnswer(w http.ResponseWriter, r *http.Request, user *auth.User) {
	r.Header.Set("Accept", "application/json")
	at, ok := s.loadAttempt(w, r, user)
	if !ok {
		return
	}
	var body struct {
		QuestionID string  `json:"question_id"`
		Answer     *int    `json:"answer"`
		Text       *string `json:"text"`
		Flagged    bool    `json:"flagged"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxAnswerHTML*2+4096)).Decode(&body); err != nil || body.QuestionID == "" {
		s.fail(w, r, http.StatusBadRequest, "Bad answer.")
		return
	}
	if body.Answer != nil && (*body.Answer < 0 || *body.Answer > 25) {
		s.fail(w, r, http.StatusBadRequest, "Bad answer.")
		return
	}
	if body.Text != nil {
		t := richtext.Clean(*body.Text)
		if richtext.Length(t) > MaxAnswer || len(t) > MaxAnswerHTML {
			s.fail(w, r, http.StatusBadRequest, "That answer is too long.")
			return
		}
		body.Text = &t
	}
	if !at.Open(s.now()) {
		s.failErr(w, r, store.ErrClosed)
		return
	}
	resp := store.Response{Answer: body.Answer, Text: body.Text, Flagged: body.Flagged}
	if err := s.store.SaveResponse(r.Context(), at.ID, body.QuestionID, resp); err != nil {
		s.failErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"saved":true}`))
}

// ping is the exam screen checking in (every 30 seconds), or telling the
// invigilator the student left or came back to the page.
func (s *Server) ping(w http.ResponseWriter, r *http.Request, user *auth.User) {
	r.Header.Set("Accept", "application/json")
	at, ok := s.loadAttempt(w, r, user)
	if !ok {
		return
	}
	var err error
	switch kind := r.URL.Query().Get("event"); {
	case kind == "":
		// The check-in: also tells the exam screen how long is left, so time
		// an invigilator adds shows without reloading.
		if err := s.store.Seen(r.Context(), at.ID); err != nil {
			s.failErr(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, `{"seconds_left":%d,"open":%t}`, max(int(at.Deadline.Sub(s.now()).Seconds()), 0), at.Status == "in_progress")
		return
	case kind == "left_page" || kind == "returned":
		err = s.store.Event(r.Context(), at.ID, kind)
	case kind == "reloaded":
		// The page was only reloaded, not left: take back its "left the page".
		err = s.store.Reloaded(r.Context(), at.ID)
	case store.EventKinds[kind] != "":
		// Camera, sound and screen alerts: only for exams that monitor them.
		a, aerr := s.store.Assessment(r.Context(), at.AssessmentID)
		if aerr != nil || !a.Settings.Proctoring {
			s.fail(w, r, http.StatusBadRequest, "This exam doesn't use camera, sound and screen monitoring.")
			return
		}
		err = s.store.Event(r.Context(), at.ID, kind)
	default:
		s.fail(w, r, http.StatusBadRequest, "Unknown event.")
		return
	}
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// submitAttempt saves the answers in the form (so the exam also works
// without JavaScript), then marks and closes the attempt.
func (s *Server) submitAttempt(w http.ResponseWriter, r *http.Request, user *auth.User) {
	at, ok := s.loadAttempt(w, r, user)
	if !ok {
		return
	}
	here := "/take/" + at.AssessmentID
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The answers couldn't be read.")
		return
	}
	if at.Open(s.now()) {
		for _, id := range at.QuestionOrder {
			resp := store.Response{Flagged: r.PostFormValue("flag_"+id) == "1"}
			raw := strings.TrimSpace(r.PostFormValue("q_" + id))
			text, hasText := r.PostForm["t_"+id]
			switch {
			case raw != "":
				n, err := strconv.Atoi(raw)
				if err != nil || n < 0 || n > 25 {
					continue
				}
				resp.Answer = &n
			case hasText:
				t := text[0]
				if len(t) > MaxAnswerHTML {
					t = t[:MaxAnswerHTML] // cleaning closes anything cut off
				}
				t = richtext.Clean(t)
				resp.Text = &t
			case !resp.Flagged:
				continue // nothing to save
			}
			if err := s.store.SaveResponse(r.Context(), at.ID, id, resp); err != nil && !errors.Is(err, store.ErrClosed) {
				s.failErr(w, r, err)
				return
			}
		}
	}
	status := "submitted"
	if !at.Open(s.now()) {
		status = "expired"
	}
	if at.Status == "in_progress" {
		if err := s.finishAttempt(r.Context(), at, status); err != nil {
			s.failErr(w, r, err)
			return
		}
	}
	http.Redirect(w, r, here, http.StatusSeeOther)
}

// paperScript shows a student their marked script and score for a written
// assessment, when teachers allow it.
func (s *Server) paperScript(w http.ResponseWriter, r *http.Request, a store.Assessment, at store.Attempt, err error) {
	if err == nil && (!a.Settings.ShowScripts || at.Score == nil) {
		err = store.ErrNotFound
	}
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	pages, err := s.store.ScriptPages(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "paper_script.html", map[string]any{
		"A": a, "Attempt": at, "Pages": pages[at.ID],
		"Report": marking.ToReport(*at.Score, a.TotalMarks, a.ReportMarks),
	})
}
