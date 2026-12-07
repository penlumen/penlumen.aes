package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/penlumen/penlumen.ams/internal/auth"
	"github.com/penlumen/penlumen.ams/internal/marking"
	"github.com/penlumen/penlumen.ams/internal/questioncsv"
	"github.com/penlumen/penlumen.ams/internal/richtext"
	"github.com/penlumen/penlumen.ams/internal/seb"
	"github.com/penlumen/penlumen.ams/internal/sms"
	"github.com/penlumen/penlumen.ams/internal/store"
)

const formTime = "2006-01-02T15:04"

// ---------- Home ----------

type assessmentRow struct {
	store.Assessment
	Window string
	Class  string
}

func (s *Server) staffHome(w http.ResponseWriter, r *http.Request, user *auth.User) {
	list, err := s.store.AssessmentsForStaff(r.Context(), user.SchoolUUID, user.BranchUUIDs)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	names := s.classNames(r.Context())
	now := s.now()
	rows := make([]assessmentRow, len(list))
	counts := map[string]int{}
	for i, a := range list {
		rows[i] = assessmentRow{Assessment: a, Window: a.Window(now), Class: className(a.ClassUUID, names)}
		counts[rows[i].Window]++
	}
	s.render(w, r, http.StatusOK, "staff_home.html", map[string]any{"Assessments": rows, "Counts": counts})
}

// classNames maps class uuid to name. Penlumen School being down only costs
// the names, never the page.
func (s *Server) classNames(ctx context.Context) map[string]string {
	names := map[string]string{}
	classes, err := s.dir.Classes(ctx)
	if err != nil {
		slog.Warn("penlumen school: classes", "error", err)
		return names
	}
	for _, c := range classes {
		names[c.UUID] = c.Name
	}
	return names
}

// className is a class's name, or "a class" if Penlumen School doesn't say.
func className(uuid string, names map[string]string) string {
	if n, ok := names[uuid]; ok {
		return n
	}
	return "a class"
}

// termName is "2026/2027 First Term", or a dash if Penlumen School is down.
func (s *Server) termName(ctx context.Context, calendar string) string {
	terms, err := s.dir.Terms(ctx)
	if err != nil {
		return "—"
	}
	for _, t := range terms {
		if t.UUID == calendar {
			return strings.TrimSpace(t.Session + " " + t.Term)
		}
	}
	return "—"
}

// ---------- The assessment form (new and edit) ----------

type assessmentForm struct {
	// Format is cbt (taken in Exams) or written (sat on paper).
	Format                            string
	PaperMarks                        string
	ShowScripts                       bool
	Title, Kind, Class, Subject, Term string
	Branch                            string // narrows the classes offered
	ReportMarks, Duration             string
	OpensAt, ClosesAt                 string
	ShuffleQuestions, ShowScore       bool
	RequireSEB                        bool
	Proctoring                        bool
	SEBKeys                           string
	Errors                            map[string]string
}

type classChoice struct {
	sms.Class
	Branch string
}

type termChoice struct {
	UUID, Label string
	Current     bool
}

// classInfo is what the form's script needs to show a class's subjects and
// its branch's terms once a class is picked.
type classInfo struct {
	Subjects []string     `json:"subjects"`
	Terms    []termChoice `json:"terms"`
}

type schoolChoices struct {
	Classes    []classChoice
	Branches   map[string]sms.Branch
	BranchList []sms.Branch // the user's branches, in the school's order
	ByClass    map[string]classInfo
	// MineOnly: a teacher, offered only the subjects they teach.
	MineOnly bool
}

// choices loads the classes (with subjects) and terms in the user's branches.
func (s *Server) choices(ctx context.Context, user *auth.User) (schoolChoices, error) {
	c := schoolChoices{Branches: map[string]sms.Branch{}, ByClass: map[string]classInfo{}}
	// Teachers (academic staff) set assessments only for the subjects they
	// teach; administrators and administrative staff for any.
	if !user.IsAdmin() {
		p, err := s.store.Person(ctx, user.Sub)
		if err != nil {
			return c, err
		}
		c.MineOnly = !p.AllSubjects()
	}
	school, err := s.dir.School(ctx)
	if err != nil {
		return c, err
	}
	for _, b := range school.Branches {
		if contains(user.BranchUUIDs, b.UUID) {
			c.Branches[b.UUID] = b
			c.BranchList = append(c.BranchList, b)
		}
	}
	classes, err := s.dir.Classes(ctx)
	if err != nil {
		return c, err
	}
	terms, err := s.dir.Terms(ctx)
	if err != nil {
		return c, err
	}
	termsByBranch := map[string][]termChoice{}
	for _, t := range terms {
		termsByBranch[t.BranchUUID] = append(termsByBranch[t.BranchUUID], termChoice{
			UUID: t.UUID, Label: strings.TrimSpace(t.Session + " " + t.Term), Current: t.Status == "ACTIVE",
		})
	}
	for _, cl := range classes {
		b, ok := c.Branches[cl.BranchUUID]
		if !ok {
			continue
		}
		if c.MineOnly {
			var mine []string
			for _, st := range cl.SubjectTeachers {
				if st.TeacherUUID != nil && *st.TeacherUUID == user.Sub {
					mine = append(mine, st.Name)
				}
			}
			if len(mine) == 0 {
				continue
			}
			cl.Subjects = mine
		}
		c.Classes = append(c.Classes, classChoice{Class: cl, Branch: b.Name})
		c.ByClass[cl.UUID] = classInfo{Subjects: cl.Subjects, Terms: termsByBranch[cl.BranchUUID]}
	}
	sort.Slice(c.Classes, func(i, j int) bool {
		if c.Classes[i].Branch != c.Classes[j].Branch {
			return c.Classes[i].Branch < c.Classes[j].Branch
		}
		return c.Classes[i].Name < c.Classes[j].Name
	})
	return c, nil
}

func (s *Server) renderForm(w http.ResponseWriter, r *http.Request, status int, c schoolChoices, f assessmentForm, a *store.Assessment) {
	info := c.ByClass[f.Class]
	// The branch: the class's, or the only one.
	for _, cl := range c.Classes {
		if cl.UUID == f.Class && f.Branch == "" {
			f.Branch = cl.BranchUUID
		}
	}
	if len(c.BranchList) == 1 {
		f.Branch = c.BranchList[0].UUID
	}
	s.render(w, r, status, "assessment_form.html", map[string]any{
		"Choices":  c,
		"Form":     f,
		"Info":     info,
		"Multi":    len(c.Branches) > 1,
		"Existing": a,
		// Correcting details students can already see (see detailsLocked).
		"Force": a != nil && r.FormValue("force") == "1",
	})
}

func (s *Server) newAssessment(w http.ResponseWriter, r *http.Request, user *auth.User) {
	choices, err := s.choices(r.Context(), user)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	now := s.now().In(s.loc).Truncate(time.Hour).Add(time.Hour)
	f := assessmentForm{
		Kind:    "ca",
		OpensAt: now.Format(formTime), ClosesAt: now.Add(2 * time.Hour).Format(formTime),
	}
	s.renderForm(w, r, http.StatusOK, choices, f, nil)
}

// readAssessmentForm checks the form; errors land in f.Errors.
func (s *Server) readAssessmentForm(r *http.Request, user *auth.User, c schoolChoices) (store.Assessment, assessmentForm) {
	f := assessmentForm{
		Format:           r.PostFormValue("format"),
		PaperMarks:       strings.TrimSpace(r.PostFormValue("paper_marks")),
		ShowScripts:      r.PostFormValue("show_scripts") == "on",
		Title:            strings.TrimSpace(r.PostFormValue("title")),
		Kind:             r.PostFormValue("kind"),
		Class:            r.PostFormValue("class"),
		Branch:           r.PostFormValue("branch"),
		Subject:          r.PostFormValue("subject"),
		Term:             r.PostFormValue("term"),
		ReportMarks:      strings.TrimSpace(r.PostFormValue("report_marks")),
		Duration:         strings.TrimSpace(r.PostFormValue("duration")),
		OpensAt:          r.PostFormValue("opens_at"),
		ClosesAt:         r.PostFormValue("closes_at"),
		ShuffleQuestions: r.PostFormValue("shuffle_questions") == "on",
		ShowScore:        r.PostFormValue("show_score") == "on",
		RequireSEB:       r.PostFormValue("require_seb") == "on",
		Proctoring:       r.PostFormValue("proctoring") == "on",
		SEBKeys:          strings.TrimSpace(r.PostFormValue("seb_keys")),
		Errors:           map[string]string{},
	}
	a := store.Assessment{
		SchoolUUID: user.SchoolUUID,
		Title:      f.Title,
		Kind:       f.Kind,
		Subject:    f.Subject,
		Settings:   store.Settings{ShuffleQuestions: f.ShuffleQuestions, ShowScore: f.ShowScore, RequireSEB: f.RequireSEB, Proctoring: f.Proctoring},
		CreatedBy:  user.Sub,
	}
	if a.Title == "" || len(a.Title) > 200 {
		f.Errors["title"] = "Give it a name, up to 200 characters."
	}
	written := f.Format == store.FormatWritten
	if written {
		// Sat on paper: no questions, times, monitoring or SEB in Exams.
		a.Settings = store.Settings{Format: store.FormatWritten, ShowScripts: f.ShowScripts}
		marks, err := strconv.ParseFloat(f.PaperMarks, 64)
		if err != nil || marks <= 0 || marks > 1000 {
			f.Errors["paper_marks"] = "Enter the paper's full marks, from 1 to 1000."
		}
		a.Settings.PaperMarks = marking.Round2(marks)
		f.RequireSEB, f.Proctoring = false, false
	} else {
		f.Format = store.FormatCBT
	}
	if f.RequireSEB {
		keys, bad := seb.ParseKeys(f.SEBKeys)
		if len(bad) > 0 {
			f.Errors["seb_keys"] = "A Config Key is 64 letters and numbers (0–9, a–f), as the SEB Config Tool shows it. Check: " + strings.Join(bad, ", ")
		}
		a.Settings.SEBConfigKeys = keys
	}
	switch a.Kind {
	case "ca":
		a.CountsTowards = "assessment"
	case "exam":
		a.CountsTowards = "examination"
	case "both":
		// Split between both columns, in the ratio of the branch's limits.
		a.CountsTowards = "both"
	default:
		f.Errors["kind"] = "Choose a type."
	}

	var class *classChoice
	for i := range c.Classes {
		if c.Classes[i].UUID == f.Class {
			class = &c.Classes[i]
		}
	}
	if class == nil {
		f.Errors["class"] = "Choose a class."
	} else if f.Branch != "" && class.BranchUUID != f.Branch {
		f.Errors["class"] = fmt.Sprintf("%s isn't in %s. Choose one of its classes, or another branch.", class.Name, c.Branches[f.Branch].Name)
	} else {
		a.BranchUUID = class.BranchUUID
		a.ClassUUID = class.UUID
		switch {
		case a.Subject == "":
			f.Errors["subject"] = "Choose a subject."
		case !contains(class.Subjects, a.Subject) && c.MineOnly:
			f.Errors["subject"] = fmt.Sprintf("You don't teach %s in %s. Ask an administrator to assign it to you.", a.Subject, class.Name)
		case !contains(class.Subjects, a.Subject):
			f.Errors["subject"] = fmt.Sprintf("%s doesn't take %s.", class.Name, a.Subject)
		}
		// Its id in Penlumen School, so scores still reach it if it's renamed.
		a.SubjectUUID = ""
		for _, st := range class.SubjectTeachers {
			if st.Name == a.Subject {
				a.SubjectUUID = st.UUID
			}
		}
		for _, t := range c.ByClass[class.UUID].Terms {
			if t.UUID == f.Term {
				a.CalendarUUID = t.UUID
			}
		}
		if a.CalendarUUID == "" {
			f.Errors["term"] = "Choose a term."
		}
	}

	marks, err := strconv.ParseFloat(f.ReportMarks, 64)
	limit := 100.0
	if b, ok := c.Branches[a.BranchUUID]; ok {
		switch a.CountsTowards {
		case "examination":
			limit = b.ExaminationMax
		case "both":
			limit = b.AssessmentMax + b.ExaminationMax
		default:
			limit = b.AssessmentMax
		}
	}
	if err != nil || marks <= 0 || marks > limit {
		f.Errors["report_marks"] = fmt.Sprintf("Enter a number from 1 to %s.", strconv.FormatFloat(limit, 'f', -1, 64))
	}
	a.ReportMarks = marking.Round2(marks)

	if written {
		now := time.Now()
		a.DurationMinutes, a.OpensAt, a.ClosesAt = 1, now, now
		return a, f
	}
	minutes, err := strconv.Atoi(f.Duration)
	if err != nil || minutes < 1 || minutes > 600 {
		f.Errors["duration"] = "Enter the minutes allowed, from 1 to 600."
	}
	a.DurationMinutes = minutes

	opens, errOpen := time.ParseInLocation(formTime, f.OpensAt, s.loc)
	closes, errClose := time.ParseInLocation(formTime, f.ClosesAt, s.loc)
	switch {
	case errOpen != nil:
		f.Errors["opens_at"] = "Choose when it opens."
	case errClose != nil:
		f.Errors["closes_at"] = "Choose when it closes."
	case !closes.After(opens):
		f.Errors["closes_at"] = "It must close after it opens."
	}
	a.OpensAt, a.ClosesAt = opens, closes
	return a, f
}

func (s *Server) createAssessment(w http.ResponseWriter, r *http.Request, user *auth.User) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form couldn't be read.")
		return
	}
	choices, err := s.choices(r.Context(), user)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	a, f := s.readAssessmentForm(r, user, choices)
	if r.PostFormValue("pick") == "class" { // no JavaScript: show the class's subjects
		f.Errors = nil
		s.renderForm(w, r, http.StatusOK, choices, f, nil)
		return
	}
	if len(f.Errors) > 0 {
		s.renderForm(w, r, http.StatusUnprocessableEntity, choices, f, nil)
		return
	}
	id, err := s.store.CreateAssessment(r.Context(), a)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	if a.Written() {
		// Nothing to sit in Exams: it's ready for scores straight away.
		if err := s.store.SetStatus(r.Context(), id, []string{"draft"}, "closed"); err != nil {
			s.failErr(w, r, err)
			return
		}
		http.Redirect(w, r, "/assessments/"+id+"/paper", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/assessments/"+id, http.StatusSeeOther)
}

// detailsLocked says why an assessment's details can't change at all
// (scores sent), or "" if they can: freely until someone starts, then only
// as a correction the teacher confirms (force).
func (s *Server) detailsLocked(a store.Assessment) string {
	if a.Status == "published" {
		return "Scores were sent to Penlumen School, so the details can't change."
	}
	return ""
}

// canEditDetails: details change freely only until someone starts.
func (s *Server) canEditDetails(ctx context.Context, a store.Assessment) bool {
	if w := a.Window(s.now()); w != "draft" && w != "upcoming" {
		return false
	}
	started, err := s.store.HasAttempts(ctx, a.ID)
	return err == nil && !started
}

func (s *Server) detailsForm(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	if msg := s.detailsLocked(a); msg != "" {
		back(w, r, "/assessments/"+a.ID, msg)
		return
	}
	if !s.canEditDetails(r.Context(), a) && r.URL.Query().Get("force") != "1" {
		http.Redirect(w, r, "/assessments/"+a.ID+"/details?force=1", http.StatusSeeOther)
		return
	}
	choices, err := s.choices(r.Context(), user)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	f := assessmentForm{
		Title: a.Title, Kind: a.Kind, Subject: a.Subject, Term: a.CalendarUUID,
		ReportMarks: strconv.FormatFloat(a.ReportMarks, 'f', -1, 64), Duration: strconv.Itoa(a.DurationMinutes),
		OpensAt: a.OpensAt.In(s.loc).Format(formTime), ClosesAt: a.ClosesAt.In(s.loc).Format(formTime),
		ShuffleQuestions: a.Settings.ShuffleQuestions, ShowScore: a.Settings.ShowScore,
		Proctoring: a.Settings.Proctoring, RequireSEB: a.Settings.RequireSEB, SEBKeys: strings.Join(a.Settings.SEBConfigKeys, "\n"),
	}
	f.Class = a.ClassUUID
	s.renderForm(w, r, http.StatusOK, choices, f, &a)
}

func (s *Server) saveDetails(w http.ResponseWriter, r *http.Request, user *auth.User) {
	existing, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	if msg := s.detailsLocked(existing); msg != "" {
		back(w, r, "/assessments/"+existing.ID, msg)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form couldn't be read.")
		return
	}
	// Students can already start: only as a correction the teacher confirms.
	forced := !s.canEditDetails(r.Context(), existing)
	if forced && r.PostFormValue("force") != "1" {
		back(w, r, "/assessments/"+existing.ID, "Students can already start. Use Edit details to correct it.")
		return
	}
	choices, err := s.choices(r.Context(), user)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	a, f := s.readAssessmentForm(r, user, choices)
	if r.PostFormValue("pick") == "class" {
		f.Errors = nil
		s.renderForm(w, r, http.StatusOK, choices, f, &existing)
		return
	}
	if forced && r.PostFormValue("confirm") != "on" {
		if f.Errors == nil {
			f.Errors = map[string]string{}
		}
		f.Errors["confirm"] = "Tick this to save while students can see the exam."
	}
	if len(f.Errors) > 0 {
		s.renderForm(w, r, http.StatusUnprocessableEntity, choices, f, &existing)
		return
	}
	a.ID = existing.ID
	if err := s.store.UpdateAssessment(r.Context(), a, forced); err != nil {
		s.failErr(w, r, err)
		return
	}
	if forced {
		slog.Info("assessment details corrected while students could start", "assessment", a.ID, "by", user.Sub)
	}
	back(w, r, "/assessments/"+a.ID, "Details saved.")
}

// ---------- The builder ----------

// loadForStaff loads the assessment in the path if the user may manage it.
func (s *Server) loadForStaff(w http.ResponseWriter, r *http.Request, user *auth.User) (store.Assessment, bool) {
	a, err := s.store.Assessment(r.Context(), r.PathValue("id"))
	if err == nil && (a.SchoolUUID != user.SchoolUUID || !contains(user.BranchUUIDs, a.BranchUUID)) {
		err = store.ErrNotFound
	}
	if err != nil {
		s.failErr(w, r, err)
		return a, false
	}
	return a, true
}

type questionForm struct {
	ID      string // set when editing a question
	Kind    string
	Body    string
	Options []string
	Answer  string
	Marks   string
	Guide   string
	Group   string // the group it's in, if any
	Error   string
}

func blankForms() (questionForm, questionForm) {
	return questionForm{Kind: "objective", Options: make([]string, 4), Marks: "1"},
		questionForm{Kind: "theory", Marks: "5"}
}

func (s *Server) editAssessment(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	if a.Written() {
		http.Redirect(w, r, "/assessments/"+a.ID+"/paper", http.StatusFound)
		return
	}
	obj, theory := blankForms()
	// "Add a question" from a group: the new-question form starts in it.
	if g := r.URL.Query().Get("group"); g != "" {
		if r.URL.Query().Get("kind") == "theory" {
			theory.Group = g
		} else {
			obj.Group = g
		}
	}
	s.renderBuilder(w, r, http.StatusOK, a, obj, theory, r.URL.Query().Get("notice"), nil)
}

// formFor fills a question form from a saved question, to edit it.
func formFor(q store.Question) questionForm {
	qf := questionForm{ID: q.ID, Kind: q.Kind, Body: q.Body, Marks: strconv.FormatFloat(q.Marks, 'f', -1, 64), Guide: q.Guide, Group: q.GroupID}
	if q.IsTheory() {
		return qf
	}
	qf.Options = append([]string{}, q.Options...)
	for len(qf.Options) < 4 {
		qf.Options = append(qf.Options, "")
	}
	if q.Answer != nil {
		qf.Answer = strconv.Itoa(*q.Answer)
	}
	return qf
}

func (s *Server) renderBuilder(w http.ResponseWriter, r *http.Request, status int, a store.Assessment, obj, theory questionForm, notice string, importErrors []questioncsv.RowError) {
	s.renderBuilderEditing(w, r, status, a, obj, theory, notice, importErrors, questionForm{})
}

// renderBuilderEditing is renderBuilder with one question's edit form
// showing a problem (edit.ID is that question).
func (s *Server) renderBuilderEditing(w http.ResponseWriter, r *http.Request, status int, a store.Assessment, obj, theory questionForm, notice string, importErrors []questioncsv.RowError, edit questionForm) {
	s.renderBuilderFull(w, r, status, a, obj, theory, notice, importErrors, edit, groupForm{})
}

// renderBuilderFull also takes a group form showing a problem (gedit).
func (s *Server) renderBuilderFull(w http.ResponseWriter, r *http.Request, status int, a store.Assessment, obj, theory questionForm, notice string, importErrors []questioncsv.RowError, edit questionForm, gedit groupForm) {
	questions, err := s.store.Questions(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	groups, err := s.store.Groups(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	// Each group's edit form, filled in; and the new-group forms.
	groupForms := map[string]groupForm{}
	var objGroups, theoryGroups []store.Group
	for _, g := range groups {
		groupForms[g.ID] = groupForm{ID: g.ID, Kind: g.Kind, Title: g.Title, Description: g.Description}
		if g.IsTheory() {
			theoryGroups = append(theoryGroups, g)
		} else {
			objGroups = append(objGroups, g)
		}
	}
	newObjGroup, newTheoryGroup := groupForm{Kind: "objective"}, groupForm{Kind: "theory"}
	switch {
	case gedit.ID != "":
		groupForms[gedit.ID] = gedit
	case gedit.Kind == "theory":
		newTheoryGroup = gedit
	case gedit.Kind != "":
		newObjGroup = gedit
	}
	// Each question's edit form, filled in.
	forms := map[string]questionForm{}
	for _, q := range questions {
		forms[q.ID] = formFor(q)
	}
	if edit.ID != "" {
		forms[edit.ID] = edit
	}
	var objective, written []store.Question
	var objMarks, theoryMarks float64
	for _, q := range questions {
		if q.IsTheory() {
			written = append(written, q)
			theoryMarks += q.Marks
		} else {
			objective = append(objective, q)
			objMarks += q.Marks
		}
	}
	s.render(w, r, status, "assessment_edit.html", map[string]any{
		"A":            a,
		"Window":       a.Window(s.now()),
		"Class":        className(a.ClassUUID, s.classNames(r.Context())),
		"Term":         s.termName(r.Context(), a.CalendarUUID),
		"Objective":    objective,
		"Theory":       written,
		"ObjItems":     builderItems(questions, groups, "objective"),
		"TheoryItems":  builderItems(questions, groups, "theory"),
		"ObjGroups":    objGroups,
		"TheoryGroups": theoryGroups,
		"GroupForms":   groupForms,
		"NewObjGroup":  newObjGroup,
		"NewThGroup":   newTheoryGroup,
		"ObjMarks":     objMarks,
		"TheoryMarks":  theoryMarks,
		"Q":            obj,
		"T":            theory,
		"Forms":        forms,
		"Notice":       notice,
		"ImportErrors": importErrors,
		"CanEdit":      s.canEditDetails(r.Context(), a),
		// After the draft, until scores are sent: questions and details can
		// be corrected.
		"Correct":           a.Status != "draft" && a.Status != "published",
		"ObjInstruction":    builderInstruction(builderItems(questions, groups, "objective"), 0, len(objective)),
		"TheoryInstruction": builderInstruction(builderItems(questions, groups, "theory"), a.TheoryAnswer, len(written)),
	})
}

// readQuestion checks a question form. Empty objective options are dropped,
// keeping track of where the right one went.
func readQuestion(r *http.Request) (store.Question, questionForm) {
	qf := questionForm{
		Kind:    r.PostFormValue("kind"),
		Body:    richtext.Clean(r.PostFormValue("body")),
		Options: r.PostForm["option"],
		Answer:  r.PostFormValue("answer"),
		Marks:   strings.TrimSpace(r.PostFormValue("marks")),
		Guide:   strings.TrimSpace(r.PostFormValue("guide")),
		Group:   r.PostFormValue("group"),
	}
	if qf.Kind != "theory" {
		qf.Kind = "objective"
	}
	for len(qf.Options) < 4 {
		qf.Options = append(qf.Options, "")
	}
	q := store.Question{Kind: qf.Kind, Body: qf.Body, Guide: qf.Guide, GroupID: qf.Group}
	marks, err := strconv.ParseFloat(qf.Marks, 64)
	if err != nil || marks <= 0 || marks > 100 {
		qf.Error = "Marks must be a number from 0.5 to 100."
	}
	q.Marks = marking.Round2(marks)
	if qf.Body == "" {
		qf.Error = "Write the question."
	}
	if qf.Kind == "theory" || qf.Error != "" {
		return q, qf
	}

	right, _ := strconv.Atoi(qf.Answer)
	answer := -1
	for i, o := range qf.Options {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if i == right && qf.Answer != "" {
			answer = len(q.Options)
		}
		q.Options = append(q.Options, o)
	}
	switch {
	case len(q.Options) < 2:
		qf.Error = "Give at least two options."
	case answer < 0:
		qf.Error = "Choose which option is right."
	}
	q.Answer = &answer
	return q, qf
}

func (s *Server) addQuestion(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form couldn't be read.")
		return
	}
	q, qf := readQuestion(r)
	if qf.Error != "" {
		obj, theory := blankForms()
		if qf.Kind == "theory" {
			theory = qf
		} else {
			obj = qf
		}
		s.renderBuilder(w, r, http.StatusUnprocessableEntity, a, obj, theory, "", nil)
		return
	}
	if err := s.store.AddQuestion(r.Context(), a.ID, q); err != nil {
		s.failErr(w, r, err)
		return
	}
	anchor := "#objective"
	if q.IsTheory() {
		anchor = "#theory"
	}
	http.Redirect(w, r, "/assessments/"+a.ID+anchor, http.StatusSeeOther)
}

// updateQuestion saves an edited question. Its section (objective or
// theory) stays; only drafts change.
func (s *Server) updateQuestion(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	old, err := s.store.Question(r.Context(), a.ID, r.PathValue("qid"))
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form couldn't be read.")
		return
	}
	// After the draft: corrections only, confirmed, until scores are sent.
	correcting := a.Status != "draft"
	if correcting && a.Status == "published" {
		back(w, r, "/assessments/"+a.ID+"#q-"+old.ID, "Scores were sent to Penlumen School, so questions can't change.")
		return
	}
	if correcting && r.PostFormValue("force") != "1" {
		back(w, r, "/assessments/"+a.ID+"#q-"+old.ID, "Students can already see this exam. Use Correct on the question to change it.")
		return
	}
	r.PostForm.Set("kind", old.Kind)
	if correcting {
		r.PostForm.Set("group", old.GroupID) // groups don't change after the draft
	}
	q, qf := readQuestion(r)
	q.ID, qf.ID = old.ID, old.ID
	if qf.Error != "" {
		obj, theory := blankForms()
		s.renderBuilderEditing(w, r, http.StatusUnprocessableEntity, a, obj, theory, "", nil, qf)
		return
	}
	if err := s.store.UpdateQuestion(r.Context(), a.ID, q); err != nil {
		s.failErr(w, r, err)
		return
	}
	if correcting {
		slog.Info("question corrected", "assessment", a.ID, "question", q.ID, "by", user.Sub)
		back(w, r, "/assessments/"+a.ID+"#q-"+q.ID, "Correction saved. Students see it when their page next loads; finished students were marked again.")
		return
	}
	// Moved into another group, or out of one.
	if _, sent := r.PostForm["group"]; sent && q.GroupID != old.GroupID {
		if err := s.store.MoveQuestion(r.Context(), a.ID, q.ID, q.GroupID); err != nil {
			s.failErr(w, r, err)
			return
		}
	}
	http.Redirect(w, r, "/assessments/"+a.ID+"#q-"+q.ID, http.StatusSeeOther)
}

func (s *Server) deleteQuestion(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	if err := s.store.DeleteQuestion(r.Context(), a.ID, r.PathValue("qid")); err != nil {
		s.failErr(w, r, err)
		return
	}
	http.Redirect(w, r, "/assessments/"+a.ID, http.StatusSeeOther)
}

// changeStatus moves an assessment through its life: schedule it, take it
// back to draft, end it now, or change when it closes (which also reopens
// a closed one).
func (s *Server) changeStatus(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	here := "/assessments/" + a.ID
	now := s.now()
	var err error
	switch r.PostFormValue("action") {
	case "schedule":
		if a.QuestionCount == 0 {
			back(w, r, here, "Add at least one question first.")
			return
		}
		if !a.ClosesAt.After(now) {
			back(w, r, here, "The closing time has passed. Edit the details first.")
			return
		}
		err = s.store.SetStatus(r.Context(), a.ID, []string{"draft"}, "scheduled")
	case "unschedule":
		if !s.canEditDetails(r.Context(), a) || a.Status != "scheduled" {
			back(w, r, here, "Students can already open it.")
			return
		}
		err = s.store.SetStatus(r.Context(), a.ID, []string{"scheduled"}, "draft")
	case "close":
		err = s.store.CloseNow(r.Context(), a.ID)
	case "closes":
		closes, perr := time.ParseInLocation(formTime, r.PostFormValue("closes_at"), s.loc)
		if perr != nil || !closes.After(now) {
			back(w, r, here, "Choose a closing time in the future.")
			return
		}
		err = s.store.SetClosing(r.Context(), a.ID, closes)
		if err == nil {
			back(w, r, here, "Closing time changed to "+closes.In(s.loc).Format("Mon 2 Jan, 15:04")+".")
			return
		}
	default:
		s.fail(w, r, http.StatusBadRequest, "Unknown action.")
		return
	}
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	http.Redirect(w, r, here, http.StatusSeeOther)
}

// deleteAssessment removes an assessment for good. Scores already sent are
// taken off report cards first (approved report cards keep them); if
// Penlumen School can't be reached, nothing is deleted.
func (s *Server) deleteAssessment(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	if r.PostFormValue("confirm") != "on" {
		back(w, r, "/assessments/"+a.ID, "Tick the box to confirm, then delete.")
		return
	}
	// Scores already on report cards stay there unless the teacher chose to
	// remove them too.
	withdraw := a.PublishedAt != nil && s.school != nil && r.PostFormValue("withdraw") == "on"
	if withdraw {
		for _, part := range scoreParts(a) {
			if err := s.school.WithdrawScores(r.Context(), part.source); err != nil {
				s.failErr(w, r, err)
				return
			}
		}
	}
	if err := s.store.DeleteAssessment(r.Context(), a.ID); err != nil {
		s.failErr(w, r, err)
		return
	}
	slog.Info("assessment deleted", "id", a.ID, "by", user.Sub, "title", a.Title)
	notice := fmt.Sprintf("Deleted %s · %s.", a.Subject, a.Title)
	switch {
	case withdraw:
		notice += " Its scores were taken off report cards."
	case a.PublishedAt != nil && s.school != nil:
		notice += " Its scores are still on report cards in Penlumen School."
	}
	back(w, r, "/", notice)
}

// ---------- Questions from CSV ----------

// maxUpload is the largest CSV accepted.
const maxUpload = 1 << 20

func (s *Server) importQuestions(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	qs, rowErrs, err := readUpload(w, r)
	if err != nil {
		obj, theory := blankForms()
		s.renderBuilder(w, r, http.StatusUnprocessableEntity, a, obj, theory, err.Error(), nil)
		return
	}
	// Groups named in the file: one added for each, before its first question.
	made := map[*store.Group]string{}
	for _, q := range qs {
		if g := q.Group; g != nil {
			if _, ok := made[g]; !ok {
				g.Description = richtext.FromText(g.Description)
				id, err := s.store.AddGroup(r.Context(), a.ID, *g)
				if err != nil {
					s.failErr(w, r, err)
					return
				}
				made[g] = id
			}
			q.GroupID = made[g]
		}
		if err := s.store.AddQuestion(r.Context(), a.ID, q); err != nil {
			s.failErr(w, r, err)
			return
		}
	}
	notice := fmt.Sprintf("Imported %d %s.", len(qs), plural(len(qs), "question", "questions"))
	if len(rowErrs) > 0 {
		notice += fmt.Sprintf(" %d %s skipped; fix them in the file and import just those.", len(rowErrs), plural(len(rowErrs), "row was", "rows were"))
	}
	a, _ = s.store.Assessment(r.Context(), a.ID)
	obj, theory := blankForms()
	s.renderBuilder(w, r, http.StatusOK, a, obj, theory, notice, rowErrs)
}

// readUpload reads the uploaded "file" as question CSV.
func readUpload(w http.ResponseWriter, r *http.Request) ([]store.Question, []questioncsv.RowError, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+4096)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		return nil, nil, fmt.Errorf("choose a CSV file of up to 1 MB")
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		return nil, nil, fmt.Errorf("choose a CSV file to import")
	}
	defer file.Close()
	qs, rowErrs, err := questioncsv.Read(file)
	// A spreadsheet holds plain text: keep it exactly as typed.
	for i := range qs {
		qs[i].Body = richtext.FromText(qs[i].Body)
	}
	return qs, rowErrs, err
}

func (s *Server) exportQuestions(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	qs, err := s.store.Questions(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	groups, err := s.store.Groups(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	byID := map[string]*store.Group{}
	for i := range groups {
		groups[i].Description = richtext.ToText(groups[i].Description)
		byID[groups[i].ID] = &groups[i]
	}
	// The file holds the words; formatting and pictures stay in the app.
	for i := range qs {
		qs[i].Body = richtext.ToText(qs[i].Body)
		qs[i].Group = byID[qs[i].GroupID]
	}
	sendCSV(w, slug(a.Subject+" "+a.Title)+"-questions.csv")
	if err := questioncsv.Write(w, qs); err != nil {
		slog.Error("export questions", "error", err)
	}
}

func sendCSV(w http.ResponseWriter, filename string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	out := strings.Trim(nonWord.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if out == "" {
		return "questions"
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// csvTemplate is an example file teachers can fill in.
func (s *Server) csvTemplate(w http.ResponseWriter, r *http.Request, user *auth.User) {
	zero := 0
	comprehension := &store.Group{Title: "Comprehension 1", Description: "Ada walked to school in the rain. She was early."}
	sendCSV(w, "questions-template.csv")
	// An objective question, a group of two (the same group name on each
	// row, the description on the first), then a theory question.
	questioncsv.Write(w, []store.Question{
		{Kind: "objective", Body: "Which part of the cell controls all its activities?",
			Options: []string{"Nucleus", "Cytoplasm", "Cell membrane", "Vacuole"}, Answer: &zero, Marks: 2},
		{Kind: "objective", Body: "Where did Ada go?", Options: []string{"School", "Market", "Church", "Home"}, Answer: &zero, Marks: 1, Group: comprehension},
		{Kind: "objective", Body: "What was the weather like?", Options: []string{"Rainy", "Sunny", "Windy", "Cold"}, Answer: &zero, Marks: 1, Group: comprehension},
		{Kind: "theory", Body: "State three differences between a plant cell and an animal cell.", Marks: 6,
			Guide: "Cell wall, large vacuole, chloroplasts: 2 marks each"},
	})
}

// answerChoices are the "answer any N" choices for a section of n
// questions: 1 to n-1.
func answerChoices(n int) []int {
	var out []int
	for i := 1; i < n; i++ {
		out = append(out, i)
	}
	return out
}

// setTheoryAnswer sets how many theory questions students answer: all, or
// any N. Allowed until scores are sent; finished students' scores are worked
// out again.
func (s *Server) setTheoryAnswer(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	here := "/assessments/" + a.ID + "#theory"
	if a.Status == "published" {
		back(w, r, here, "Scores were sent to Penlumen School, so this can't change.")
		return
	}
	questions, err := s.store.Questions(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	theory := 0
	for _, q := range questions {
		if q.IsTheory() {
			theory++
		}
	}
	n, err := strconv.Atoi(r.PostFormValue("answer"))
	if err != nil || n < 0 || n >= theory {
		n = 0 // all of them
	}
	if err := s.store.SetTheoryAnswer(r.Context(), a.ID, n); err != nil {
		s.failErr(w, r, err)
		return
	}
	slog.Info("theory answer count set", "assessment", a.ID, "answer", n, "by", user.Sub)
	msg := "Students answer all the theory questions."
	if n > 0 {
		msg = fmt.Sprintf("Students answer any %d of the %d theory questions; each student's best %d count.", n, theory, n)
	}
	if a.Status != "draft" {
		msg += " Scores of students who finished were worked out again."
	}
	back(w, r, here, msg)
}
