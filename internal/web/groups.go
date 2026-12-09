package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/richtext"
	"github.com/penlumen/penlumen.aes/internal/store"
)

// Question groups: a name and a description (a passage to read, instructions,
// a case study…) that the group's questions answer. Built on the assessment
// page, in either section.

type groupForm struct {
	ID          string // set when editing a group
	Kind        string
	Title       string
	Description string
	Error       string
}

// builderQuestion is a question as the builder lists it, numbered within
// its section.
type builderQuestion struct {
	store.Question
	N int
}

// builderItem is one entry in a section: an ungrouped question, or a group
// with its questions.
type builderItem struct {
	Question    *builderQuestion
	Group       *store.Group
	Questions   []builderQuestion
	First, Last int // the group's question numbers
}

// builderItems puts a section's questions and groups in order, numbering
// the questions.
func builderItems(questions []store.Question, groups []store.Group, kind string) []builderItem {
	type entry struct {
		pos  int
		item builderItem
	}
	var entries []entry
	byGroup := map[string]int{}
	for _, g := range groups {
		if g.Kind != kind {
			continue
		}
		g := g
		byGroup[g.ID] = len(entries)
		entries = append(entries, entry{g.Position, builderItem{Group: &g}})
	}
	for _, q := range questions {
		if q.Kind != kind {
			continue
		}
		if i, ok := byGroup[q.GroupID]; ok {
			entries[i].item.Questions = append(entries[i].item.Questions, builderQuestion{Question: q})
			continue
		}
		bq := builderQuestion{Question: q}
		entries = append(entries, entry{q.Position, builderItem{Question: &bq}})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].pos < entries[j].pos })
	// Numbered as students see them: objective straight through from 1,
	// groups included; theory's questions outside groups from 1, and each
	// theory group's from 1 again.
	out := make([]builderItem, len(entries))
	n := 0
	for i, e := range entries {
		it := e.item
		if it.Question != nil {
			n++
			it.Question.N = n
		}
		if kind == "objective" {
			for k := range it.Questions {
				n++
				it.Questions[k].N = n
			}
		} else {
			for k := range it.Questions {
				it.Questions[k].N = k + 1
			}
		}
		if len(it.Questions) > 0 {
			it.First, it.Last = it.Questions[0].N, it.Questions[len(it.Questions)-1].N
		}
		out[i] = it
	}
	return out
}

func readGroup(r *http.Request) (store.Group, groupForm) {
	gf := groupForm{
		Kind:        r.PostFormValue("kind"),
		Title:       strings.TrimSpace(r.PostFormValue("title")),
		Description: richtext.Clean(r.PostFormValue("description")),
	}
	if gf.Kind != "theory" {
		gf.Kind = "objective"
	}
	switch {
	case gf.Title == "":
		gf.Error = "Give the group a name, e.g. Comprehension 1."
	case len(gf.Title) > 200:
		gf.Error = "Keep the name to 200 characters."
	}
	return store.Group{Kind: gf.Kind, Title: gf.Title, Description: gf.Description}, gf
}

func (s *Server) addGroup(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	g, gf := readGroup(r)
	if gf.Error != "" {
		s.renderBuilderGroup(w, r, http.StatusUnprocessableEntity, a, gf)
		return
	}
	id, err := s.store.AddGroup(r.Context(), a.ID, g)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	http.Redirect(w, r, "/assessments/"+a.ID+"#g-"+id, http.StatusSeeOther)
}

func (s *Server) updateGroup(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	old, err := s.store.Group(r.Context(), a.ID, r.PathValue("gid"))
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form couldn't be read.")
		return
	}
	// After the draft: corrections only, confirmed, until scores are sent.
	here := "/assessments/" + a.ID + "#g-" + old.ID
	correcting := a.Status != "draft"
	if correcting && a.Status == "published" {
		back(w, r, here, "Scores were sent to Penlumen School, so groups can't change.")
		return
	}
	if correcting && r.PostFormValue("force") != "1" {
		back(w, r, here, "Students can already see this exam. Use Correct on the group to change it.")
		return
	}
	r.PostForm.Set("kind", old.Kind)
	g, gf := readGroup(r)
	g.ID, gf.ID = old.ID, old.ID
	if gf.Error != "" {
		s.renderBuilderGroup(w, r, http.StatusUnprocessableEntity, a, gf)
		return
	}
	if err := s.store.UpdateGroup(r.Context(), a.ID, g); err != nil {
		s.failErr(w, r, err)
		return
	}
	if correcting {
		slog.Info("group corrected", "assessment", a.ID, "group", g.ID, "by", user.Sub)
		back(w, r, here, "Group corrected. Students see it when their page next loads.")
		return
	}
	http.Redirect(w, r, here, http.StatusSeeOther)
}

// deleteGroup removes a group, keeping its questions (as ordinary ones)
// unless "questions" is "delete".
func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	withQuestions := r.PostFormValue("questions") == "delete"
	if err := s.store.DeleteGroup(r.Context(), a.ID, r.PathValue("gid"), withQuestions); err != nil {
		s.failErr(w, r, err)
		return
	}
	notice := "Group deleted. Its questions are now at the end of the section."
	if withQuestions {
		notice = "Group and its questions deleted."
	}
	back(w, r, "/assessments/"+a.ID, notice)
}

// renderBuilderGroup is the builder with a group form showing a problem: a
// new group's (gf.ID empty) or an edited one's.
func (s *Server) renderBuilderGroup(w http.ResponseWriter, r *http.Request, status int, a store.Assessment, gf groupForm) {
	obj, theory := blankForms()
	s.renderBuilderFull(w, r, status, a, obj, theory, "", nil, questionForm{}, gf)
}

// setGroupAnswer sets how many of a theory group's questions students
// answer: all, or any N. Like the section's, it can change until scores are
// sent; finished students' scores are worked out again.
func (s *Server) setGroupAnswer(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	gid := r.PathValue("gid")
	here := "/assessments/" + a.ID + "#g-" + gid
	if a.Status == "published" {
		back(w, r, here, "Scores were sent to Penlumen School, so this can't change.")
		return
	}
	g, err := s.store.Group(r.Context(), a.ID, gid)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	if !g.IsTheory() {
		back(w, r, here, "Students answer every objective question.")
		return
	}
	questions, err := s.store.Questions(r.Context(), a.ID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	size := 0
	for _, q := range questions {
		if q.GroupID == g.ID {
			size++
		}
	}
	n, err := strconv.Atoi(r.PostFormValue("answer"))
	if err != nil || n < 0 || n >= size {
		n = 0 // all of them
	}
	if err := s.store.SetGroupAnswer(r.Context(), a.ID, g.ID, n); err != nil {
		s.failErr(w, r, err)
		return
	}
	slog.Info("group answer count set", "assessment", a.ID, "group", g.ID, "answer", n, "by", user.Sub)
	msg := fmt.Sprintf("Students answer all the questions in %s.", g.Title)
	if n > 0 {
		msg = fmt.Sprintf("Students answer any %d of the %d questions in %s; each student's best %d count.", n, size, g.Title, n)
	}
	if a.Status != "draft" {
		msg += " Scores of students who finished were worked out again."
	}
	back(w, r, here, msg)
}

// questionNumbers numbers questions as students see them, given in their
// order: the objective section counts all its questions from 1, groups
// included; the theory section counts its questions outside groups from 1,
// and each theory group counts its own from 1 again.
func questionNumbers(questions []store.Question) map[string]int {
	out := map[string]int{}
	loose, inGroup := map[string]int{}, map[string]int{}
	for _, q := range questions {
		if q.GroupID != "" && q.IsTheory() {
			inGroup[q.GroupID]++
			out[q.ID] = inGroup[q.GroupID]
		} else {
			loose[q.Kind]++
			out[q.ID] = loose[q.Kind]
		}
	}
	return out
}

// moveGroup moves a group up or down its section, past the question or
// group next to it, in a draft.
func (s *Server) moveGroup(w http.ResponseWriter, r *http.Request, user *auth.User) {
	a, ok := s.loadForStaff(w, r, user)
	if !ok {
		return
	}
	gid := r.PathValue("gid")
	step := 1
	if r.PostFormValue("dir") == "up" {
		step = -1
	}
	if _, err := s.store.MoveGroup(r.Context(), a.ID, gid, step); err != nil {
		s.failErr(w, r, err)
		return
	}
	http.Redirect(w, r, "/assessments/"+a.ID+"#g-"+gid, http.StatusSeeOther)
}

// instructionRun is a stretch of a section for its instruction: questions
// outside groups (numbered First to Last), or one group with Count
// questions.
type instructionRun struct {
	Group              *store.Group
	First, Last, Count int
}

// sectionInstruction is what a section tells students to answer, made from
// its groups' settings, e.g. "Answer all of questions 1–2, all in
// Comprehension 1 and any 4 in Essays." With no "any N" group it's "Answer
// all questions." (sectionAny is the section's own "answer any N" from
// before groups had it, if it's still set.)
func sectionInstruction(runs []instructionRun, sectionAny, total int) string {
	if total == 0 {
		return ""
	}
	if sectionAny > 0 && sectionAny < total {
		return fmt.Sprintf("Answer any %d of the %d questions.", sectionAny, total)
	}
	anyN := false
	for _, r := range runs {
		if r.Group != nil && r.Group.Answer > 0 && r.Group.Answer < r.Count {
			anyN = true
		}
	}
	if !anyN {
		return "Answer all questions."
	}
	var parts []string
	for _, r := range runs {
		switch {
		case r.Group == nil && r.First == r.Last:
			parts = append(parts, fmt.Sprintf("question %d", r.First))
		case r.Group == nil:
			parts = append(parts, fmt.Sprintf("all of questions %d–%d", r.First, r.Last))
		case r.Group.Answer > 0 && r.Group.Answer < r.Count:
			parts = append(parts, fmt.Sprintf("any %d in %s", r.Group.Answer, r.Group.Title))
		default:
			parts = append(parts, "all in "+r.Group.Title)
		}
	}
	text := parts[0]
	if n := len(parts); n > 1 {
		text = strings.Join(parts[:n-1], ", ") + " and " + parts[n-1]
	}
	return "Answer " + text + "."
}

// builderInstruction is sectionInstruction for a section in the builder.
func builderInstruction(items []builderItem, sectionAny, total int) string {
	var runs []instructionRun
	for _, it := range items {
		if it.Question != nil {
			if n := len(runs); n > 0 && runs[n-1].Group == nil {
				runs[n-1].Last, runs[n-1].Count = it.Question.N, runs[n-1].Count+1
				continue
			}
			runs = append(runs, instructionRun{First: it.Question.N, Last: it.Question.N, Count: 1})
			continue
		}
		runs = append(runs, instructionRun{Group: it.Group, Count: len(it.Questions)})
	}
	return sectionInstruction(runs, sectionAny, total)
}
