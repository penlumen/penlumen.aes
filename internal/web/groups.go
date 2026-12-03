package web

import (
	"net/http"
	"sort"
	"strings"

	"github.com/penlumen/penlumen.ams/internal/auth"
	"github.com/penlumen/penlumen.ams/internal/richtext"
	"github.com/penlumen/penlumen.ams/internal/store"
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
	out := make([]builderItem, len(entries))
	n := 0
	for i, e := range entries {
		it := e.item
		if it.Question != nil {
			n++
			it.Question.N = n
		}
		it.First = n + 1
		for k := range it.Questions {
			n++
			it.Questions[k].N = n
		}
		it.Last = n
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
	http.Redirect(w, r, "/assessments/"+a.ID+"#g-"+g.ID, http.StatusSeeOther)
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
