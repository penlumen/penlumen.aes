package web

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/penlumen/penlumen.aes/internal/store"
)

// Questions can be grouped under a name and a description; a group's
// questions stay together, come with the description on the exam page, and survive a CSV
// round trip.
func TestQuestionGroups(t *testing.T) {
	h := newHarness(t)
	t0 := h.now
	local := func(d time.Duration) string { return t0.Add(d).Format(formTime) }
	_, _, loc := h.do(&teacher, "POST", "/assessments", url.Values{
		"title": {"English"}, "kind": {"exam"}, "subject": {"Basic Science"}, "class": {"class-2a"}, "term": {"term-1"},
		"report_marks": {"60"}, "duration": {"30"}, "opens_at": {local(time.Hour)}, "closes_at": {local(2 * time.Hour)},
		"shuffle_questions": {"on"}})
	id := strings.TrimPrefix(loc, "/assessments/")
	here := "/assessments/" + id
	objective := func(body, group string) {
		t.Helper()
		code, page, _ := h.do(&teacher, "POST", here+"/questions", url.Values{"kind": {"objective"}, "body": {body},
			"option": {"Yes", "No", "", ""}, "answer": {"0"}, "marks": {"1"}, "group": {group}})
		if code != 303 {
			t.Fatalf("add %q: %d\n%s", body, code, page)
		}
	}

	// A group needs a name.
	code, page, _ := h.do(&teacher, "POST", here+"/groups", url.Values{"kind": {"objective"}, "title": {" "}, "description": {"<p>x</p>"}})
	expect(t, "group without a name", code, 422)
	mustContain(t, "group without a name", page, "Give the group a name")

	objective("Before any group?", "")
	_, _, loc = h.do(&teacher, "POST", here+"/groups", url.Values{"kind": {"objective"}, "title": {"Comprehension 1"},
		"description": {"<p>Ada walked to <b>school</b> in the rain.</p>"}})
	group := strings.TrimPrefix(loc, here+"#g-")
	if len(group) != 36 {
		t.Fatalf("new group went to %q", loc)
	}
	objective("After the group", "")
	objective("Who walked?", group)
	objective("Was it raining?", group)

	_, page, _ = h.do(&teacher, "GET", here+"?group="+group+"&kind=objective", nil)
	mustContain(t, "builder", page, `id="g-`+group+`"`, "Group · 2 questions", "Comprehension 1", "data-group-toggle",
		"Ada walked to <b>school</b> in the rain.", "Add a question to this group",
		`<option value="`+group+`" selected>Comprehension 1</option>`)
	// In order: the ungrouped one, the group (its two), then the one after.
	orderRe := regexp.MustCompile(`<div class="rich min-w-0">(?:<p>)?([^<]+)`)
	order := orderRe.FindAllStringSubmatch(page, -1)
	var got []string
	for _, m := range order {
		got = append(got, m[1])
	}
	if strings.Join(got, "|") != "Before any group?|Who walked?|Was it raining?|After the group" {
		t.Fatalf("builder order = %v", got)
	}
	// Moved down past "After the group", then back up.
	builderOrder := func() string {
		_, page, _ := h.do(&teacher, "GET", here, nil)
		var got []string
		for _, m := range orderRe.FindAllStringSubmatch(page, -1) {
			got = append(got, m[1])
		}
		return strings.Join(got, "|")
	}
	_, _, loc = h.do(&teacher, "POST", here+"/groups/"+group+"/move", url.Values{"dir": {"down"}})
	mustContain(t, "move down", loc, "#g-"+group)
	if got := builderOrder(); got != "Before any group?|After the group|Who walked?|Was it raining?" {
		t.Fatalf("after moving down: %s", got)
	}
	h.do(&teacher, "POST", here+"/groups/"+group+"/move", url.Values{"dir": {"down"}}) // already last: stays
	h.do(&teacher, "POST", here+"/groups/"+group+"/move", url.Values{"dir": {"up"}})
	if got := builderOrder(); got != "Before any group?|Who walked?|Was it raining?|After the group" {
		t.Fatalf("after moving back up: %s", got)
	}

	// Renamed; then a question moved out of the group and back in.
	_, _, loc = h.do(&teacher, "POST", here+"/groups/"+group, url.Values{"title": {"Description A"}, "description": {"<p>Ada walked to school in the rain.</p>"}})
	mustContain(t, "rename", loc, "#g-"+group)
	qs, _ := h.store.Questions(t.Context(), id)
	var after string
	for _, q := range qs {
		if strings.Contains(q.Body, "After the group") {
			after = q.ID
		}
	}
	code, _, _ = h.do(&teacher, "POST", here+"/questions/"+after, url.Values{"body": {"After the group"},
		"option": {"Yes", "No", "", ""}, "answer": {"0"}, "marks": {"1"}, "group": {group}})
	expect(t, "move into the group", code, 303)
	qs, _ = h.store.Questions(t.Context(), id)
	if qs[3].ID != after || qs[3].GroupID != group {
		t.Fatalf("after moving in: last question %q in group %q", qs[3].Body, qs[3].GroupID)
	}

	// Deleting a group keeps its questions, unless asked.
	for _, mode := range []string{"keep", "delete"} {
		_, _, loc = h.do(&teacher, "POST", here+"/groups", url.Values{"kind": {"objective"}, "title": {"Temp " + mode}})
		temp := strings.TrimPrefix(loc, here+"#g-")
		objective("In temp "+mode, temp)
		_, _, loc = h.do(&teacher, "POST", here+"/groups/"+temp+"/delete", url.Values{"questions": {mode}})
		mustContain(t, "delete group "+mode, loc, "Group")
		qs, _ = h.store.Questions(t.Context(), id)
		var found *store.Question
		for i := range qs {
			if strings.Contains(qs[i].Body, "In temp "+mode) {
				found = &qs[i]
			}
		}
		switch {
		case mode == "keep" && (found == nil || found.GroupID != "" || qs[len(qs)-1].ID != found.ID):
			t.Fatalf("kept question: %+v", found)
		case mode == "delete" && found != nil:
			t.Fatal("the group's question wasn't deleted")
		}
	}
	h.do(&teacher, "POST", here+"/questions/"+qs[len(qs)-1].ID+"/delete", url.Values{})

	// CSV: the group and its description go out and come back.
	_, csvText, _ := h.do(&teacher, "GET", here+"/questions.csv", nil)
	mustContain(t, "export", csvText, ",group,description\n", "Description A,Ada walked to school in the rain.\n", ",Description A,\n")
	code, page, _ = h.upload(&teacher, here+"/import",
		"type,question,option_a,option_b,answer,marks,group,description\n"+
			"objective,Q1?,A,B,A,1,Poem,Roses are red.\n"+
			"objective,Q2?,A,B,B,1,poem,\n", nil)
	expect(t, "import", code, 200)
	mustContain(t, "import", page, "Imported 2 questions", "Poem", "Roses are red.")
	groups, _ := h.store.Groups(t.Context(), id)
	if len(groups) != 2 || groups[1].Title != "Poem" {
		t.Fatalf("groups after import: %+v", groups)
	}

	// The exam: shuffled, but each group's questions stay together and in
	// order, with the description.
	h.do(&teacher, "POST", here+"/status", url.Values{"action": {"schedule"}})
	h.now = t0.Add(70 * time.Minute)
	h.do(&amina, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	_, page, _ = h.do(&amina, "GET", "/take/"+id, nil)
	mustContain(t, "exam page", page, "data-description", "Description A", "Ada walked to school in the rain.", "Roses are red.")
	// Objective numbering runs straight through the section, groups
	// included: one question, then Description A's three (2–4), then Poem's
	// two (5–6).
	mustContain(t, "objective numbering", page,
		`Description A<span class="font-normal text-muted"> · for questions 2–4</span>`,
		`Poem<span class="font-normal text-muted"> · for questions 5–6</span>`,
		"Question 2 of 6 · Description A</span>", "Question 4 of 6 · Description A</span>",
		"Question 6 of 6 · Poem</span>")
	if regexp.MustCompile(`Question 1 of \d+ · (Description A|Poem)</span>`).MatchString(page) {
		t.Errorf("an objective group's questions restart at 1")
	}

	// Groups are locked with the questions once it's scheduled.
	code, _, _ = h.do(&teacher, "POST", here+"/groups/"+group+"/delete", url.Values{"questions": {"keep"}})
	if code == 303 {
		t.Error("a scheduled exam's group was deleted")
	}
}

// Shuffling stays inside groups: each group keeps its place, with its
// questions shuffled among themselves, and questions outside groups are
// shuffled among the places outside groups.
func TestQuestionOrderShufflesInsideGroups(t *testing.T) {
	qs := []store.Question{{ID: "a"}, {ID: "g1", GroupID: "G"}, {ID: "g2", GroupID: "G"}, {ID: "g3", GroupID: "G"},
		{ID: "b"}, {ID: "h1", GroupID: "H"}, {ID: "h2", GroupID: "H"}, {ID: "c"}}
	if got := strings.Join(questionOrder(qs, false), ""); got != "ag1g2g3bh1h2c" {
		t.Fatalf("unshuffled: %s", got)
	}
	in := func(id string, set ...string) bool { return slices.Contains(set, id) }
	groupOrders, looseOrders := map[string]bool{}, map[string]bool{}
	for i := 0; i < 300; i++ {
		got := questionOrder(qs, true)
		if len(got) != 8 {
			t.Fatalf("shuffled: %v", got)
		}
		for _, p := range []int{1, 2, 3} {
			if !in(got[p], "g1", "g2", "g3") {
				t.Fatalf("group G moved: %v", got)
			}
		}
		for _, p := range []int{5, 6} {
			if !in(got[p], "h1", "h2") {
				t.Fatalf("group H moved: %v", got)
			}
		}
		for _, p := range []int{0, 4, 7} {
			if !in(got[p], "a", "b", "c") {
				t.Fatalf("a question outside groups went into one: %v", got)
			}
		}
		groupOrders[strings.Join(got[1:4], "")] = true
		looseOrders[got[0]+got[4]+got[7]] = true
	}
	if len(groupOrders) < 2 || len(looseOrders) < 2 {
		t.Fatalf("not shuffled: %d group orders, %d orders outside groups", len(groupOrders), len(looseOrders))
	}
}

// The downloadable template, row for row.
func TestQuestionsTemplate(t *testing.T) {
	h := newHarness(t)
	_, body, _ := h.do(&teacher, "GET", "/questions-template.csv", nil)
	want := "type,question,option_a,option_b,option_c,option_d,option_e,option_f,answer,marks,marking_guide,group,description\n" +
		"objective,Which part of the cell controls all its activities?,Nucleus,Cytoplasm,Cell membrane,Vacuole,,,A,2,,,\n" +
		"objective,Where did Ada go?,School,Market,Church,Home,,,A,1,,Comprehension 1,Ada walked to school in the rain. She was early.\n" +
		"objective,What was the weather like?,Rainy,Sunny,Windy,Cold,,,A,1,,Comprehension 1,\n" +
		"theory,State three differences between a plant cell and an animal cell.,,,,,,,,6,\"Cell wall, large vacuole, chloroplasts: 2 marks each\",,\n"
	if body != want {
		t.Fatalf("template:\n%s\nwant:\n%s", body, want)
	}
}

// Without groups, objective questions are shuffled among themselves and
// theory questions among themselves.
func TestQuestionOrderShufflesEachSection(t *testing.T) {
	qs := []store.Question{{ID: "o1", Kind: "objective"}, {ID: "o2", Kind: "objective"}, {ID: "o3", Kind: "objective"},
		{ID: "t1", Kind: "theory"}, {ID: "t2", Kind: "theory"}, {ID: "t3", Kind: "theory"}}
	objective, theory := map[string]bool{}, map[string]bool{}
	for i := 0; i < 300; i++ {
		got := questionOrder(qs, true)
		for p, id := range got {
			if (p < 3) != strings.HasPrefix(id, "o") {
				t.Fatalf("objective and theory mixed: %v", got)
			}
		}
		objective[strings.Join(got[:3], "")] = true
		theory[strings.Join(got[3:], "")] = true
	}
	if len(objective) < 2 || len(theory) < 2 {
		t.Fatalf("not shuffled: %d objective orders, %d theory orders", len(objective), len(theory))
	}
}

// A section's instruction comes from its groups' settings.
func TestSectionInstruction(t *testing.T) {
	c := &store.Group{Title: "Group C"}
	d := &store.Group{Title: "Group D", Answer: 4}
	cases := []struct {
		runs []instructionRun
		any  int
		want string
	}{
		{[]instructionRun{{First: 1, Last: 5, Count: 5}}, 0, "Answer all questions."},
		{[]instructionRun{{Group: c, Count: 3}, {Group: d, Count: 6}}, 0, "Answer all in Group C and any 4 in Group D."},
		{[]instructionRun{{First: 1, Last: 2, Count: 2}, {Group: c, Count: 3}, {Group: d, Count: 6}}, 0,
			"Answer all of questions 1–2, all in Group C and any 4 in Group D."},
		{[]instructionRun{{Group: d, Count: 6}, {First: 1, Last: 1, Count: 1}}, 0, "Answer any 4 in Group D and question 1."},
		{[]instructionRun{{Group: &store.Group{Title: "E", Answer: 3}, Count: 3}}, 0, "Answer all questions."}, // any 3 of 3 is all
		{[]instructionRun{{First: 1, Last: 7, Count: 7}}, 4, "Answer any 4 of the 7 questions."},               // the older section setting
	}
	for _, c := range cases {
		total := 0
		for _, r := range c.runs {
			total += r.Count
		}
		if got := sectionInstruction(c.runs, c.any, total); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

// Objective questions are numbered straight through their section, groups
// included; only theory groups count from 1 again.
func TestQuestionNumbers(t *testing.T) {
	qs := []store.Question{
		{ID: "o1", Kind: "objective"},
		{ID: "o2", Kind: "objective", GroupID: "G"}, {ID: "o3", Kind: "objective", GroupID: "G"},
		{ID: "o4", Kind: "objective"},
		{ID: "o5", Kind: "objective", GroupID: "H"},
		{ID: "t1", Kind: "theory"},
		{ID: "t2", Kind: "theory", GroupID: "T"}, {ID: "t3", Kind: "theory", GroupID: "T"},
		{ID: "t4", Kind: "theory"},
		{ID: "t5", Kind: "theory", GroupID: "U"},
	}
	want := map[string]int{"o1": 1, "o2": 2, "o3": 3, "o4": 4, "o5": 5, "t1": 1, "t2": 1, "t3": 2, "t4": 2, "t5": 1}
	got := questionNumbers(qs)
	for id, n := range want {
		if got[id] != n {
			t.Errorf("question %s numbered %d, want %d", id, got[id], n)
		}
	}

	// The builder numbers them the same way, with each group's range.
	groups := []store.Group{
		{ID: "G", Kind: "objective", Position: 1}, {ID: "H", Kind: "objective", Position: 3},
		{ID: "T", Kind: "theory", Position: 1}, {ID: "U", Kind: "theory", Position: 3},
	}
	for i := range qs {
		qs[i].Position = map[string]int{"o1": 0, "o4": 2, "t1": 0, "t4": 2}[qs[i].ID]
	}
	check := func(kind string, want []int, ranges [][2]int) {
		t.Helper()
		var nums []int
		var rs [][2]int
		for _, it := range builderItems(qs, groups, kind) {
			if it.Question != nil {
				nums = append(nums, it.Question.N)
				continue
			}
			for _, q := range it.Questions {
				nums = append(nums, q.N)
			}
			rs = append(rs, [2]int{it.First, it.Last})
		}
		if !slices.Equal(nums, want) || !slices.Equal(rs, ranges) {
			t.Errorf("%s builder: numbers %v ranges %v, want %v %v", kind, nums, rs, want, ranges)
		}
	}
	check("objective", []int{1, 2, 3, 4, 5}, [][2]int{{2, 3}, {5, 5}})
	check("theory", []int{1, 1, 2, 2, 1}, [][2]int{{1, 2}, {1, 1}})
}
