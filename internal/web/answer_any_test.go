package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/penlumen/penlumen.aes/internal/store"
)

// A live exam with one objective question (right answer B, 1 mark) and
// three theory questions (10, 10 and 5 marks), and Amina's finished
// attempt: she picked A and answered all three theory questions.
func liveExamWithTheory(t *testing.T, h *harness) (id, attempt string, obj store.Question, theory []store.Question) {
	t.Helper()
	t0 := h.now
	local := func(d time.Duration) string { return t0.Add(d).Format(formTime) }
	_, _, loc := h.do(&teacher, "POST", "/assessments", url.Values{
		"title": {"Terminal exam"}, "kind": {"exam"}, "subject": {"Basic Science"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"60"}, "duration": {"30"},
		"opens_at": {local(time.Hour)}, "closes_at": {local(3 * time.Hour)}})
	id = strings.TrimPrefix(loc, "/assessments/")
	h.do(&teacher, "POST", "/assessments/"+id+"/questions", url.Values{
		"kind": {"objective"}, "body": {"Pick B"}, "option": {"A", "B", "", ""}, "answer": {"1"}, "marks": {"1"}})
	for _, m := range []string{"10", "10", "5"} {
		h.do(&teacher, "POST", "/assessments/"+id+"/questions", url.Values{
			"kind": {"theory"}, "body": {"Explain " + m}, "marks": {m}})
	}
	qs, err := h.store.Questions(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.IsTheory() {
			theory = append(theory, q)
		} else {
			obj = q
		}
	}
	h.do(&teacher, "POST", "/assessments/"+id+"/status", url.Values{"action": {"schedule"}})
	h.now = t0.Add(70 * time.Minute)
	h.do(&amina, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	_, body, _ := h.do(&amina, "GET", "/take/"+id, nil)
	attempt = attemptID(body)
	answers := url.Values{"q_" + obj.ID: {"0"}}
	for _, q := range theory {
		answers.Set("t_"+q.ID, "<p>My answer</p>")
	}
	h.do(&amina, "POST", "/attempts/"+attempt+"/submit", answers)
	return id, attempt, obj, theory
}

func scoreOf(t *testing.T, h *harness, attempt string) float64 {
	t.Helper()
	at, err := h.store.Attempt(t.Context(), attempt)
	if err != nil || at.Score == nil {
		t.Fatalf("attempt %s: %v %v", attempt, at.Score, err)
	}
	return *at.Score
}

func TestAnswerAnyTheory(t *testing.T) {
	h := newHarness(t)
	id, attempt, _, theory := liveExamWithTheory(t, h)
	total := func() float64 {
		a, err := h.store.Assessment(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return a.TotalMarks
	}
	if got := total(); got != 26 {
		t.Fatalf("total before: %v, want 26", got)
	}

	// The teacher marks all three: 8, 6 and 5.
	h.do(&teacher, "POST", "/marking/"+id+"/"+attempt, url.Values{
		"score_" + theory[0].ID: {"8"}, "score_" + theory[1].ID: {"6"}, "score_" + theory[2].ID: {"5"}})
	if got := scoreOf(t, h, attempt); got != 19 {
		t.Fatalf("score with all counted: %v, want 19", got)
	}

	// While the exam is live: answer any 2 of 3. The total counts the two
	// highest-marked questions; Amina's best two count.
	_, page, _ := h.do(&teacher, "GET", "/assessments/"+id, nil)
	// The section has no "answer any" control of its own now (groups do),
	// and says what students see.
	mustContain(t, "builder", page, "Students see: <span class=\"font-medium text-fg\">Answer all questions.</span>")
	mustNotContain(t, "builder", page, `action="/assessments/`+id+`/theory-answer"`)
	_, _, loc := h.do(&teacher, "POST", "/assessments/"+id+"/theory-answer", url.Values{"answer": {"2"}})
	mustContain(t, "set any 2", loc, "any+2+of+the+3", "worked+out+again", "#theory")
	if got := total(); got != 21 {
		t.Fatalf("total with any 2: %v, want 21", got)
	}
	if got := scoreOf(t, h, attempt); got != 14 {
		t.Fatalf("score with best 2: %v, want 14", got)
	}
	_, page, _ = h.do(&teacher, "GET", "/assessments/"+id, nil)
	// Set before groups had it: shown as an older setting, with a way to
	// remove it.
	mustContain(t, "builder after", page, "answer any 2 of 3\" (an older setting)", "Remove it",
		"Answer any 2 of the 3 questions.")
	_, page, _ = h.do(&teacher, "GET", "/marking/"+id, nil)
	mustContain(t, "marking", page, "their best 2 count")

	// Students writing see the rule.
	h.do(&tobi, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	_, page, _ = h.do(&tobi, "GET", "/take/"+id, nil)
	// Theory is numbered from 1 again: question 1 of 1 objective, then
	// questions 1–3 of 3 theory.
	mustContain(t, "numbering", page, "Question 1 of 1</span>", "Question 1 of 3</span>", "Question 3 of 3</span>",
		`aria-label="Objective, question 1"`, `aria-label="Theory, question 1"`, "Section · Objective")
	mustNotContain(t, "section labels", page, "Section A", "Section B")
	mustNotContain(t, "numbering", page, "Question 4 of")
	mustContain(t, "exam page", page, `data-answer-any="2"`, "Answer any 2 of the 3 questions.", "data-any-status")

	// Out of range means all; back to all, the scores follow.
	h.do(&teacher, "POST", "/assessments/"+id+"/theory-answer", url.Values{"answer": {"3"}})
	if got := total(); got != 26 {
		t.Fatalf("total back to all: %v", got)
	}
	if got := scoreOf(t, h, attempt); got != 19 {
		t.Fatalf("score back to all: %v", got)
	}
	_, page, _ = h.do(&tobi, "GET", "/take/"+id, nil)
	mustNotContain(t, "exam page with all", page, "data-answer-any", "answer any")
}

func TestCorrectionsOnALiveExam(t *testing.T) {
	h := newHarness(t)
	id, attempt, obj, theory := liveExamWithTheory(t, h)
	h.do(&teacher, "POST", "/marking/"+id+"/"+attempt, url.Values{
		"score_" + theory[0].ID: {"8"}, "score_" + theory[1].ID: {"6"}, "score_" + theory[2].ID: {"5"}})
	if got := scoreOf(t, h, attempt); got != 19 { // A was marked wrong
		t.Fatalf("score before: %v", got)
	}

	_, page, _ := h.do(&teacher, "GET", "/assessments/"+id, nil)
	mustContain(t, "builder", page, "data-correcting", "Correct question 1", `name="force" value="1"`, "Correct details")

	// The key was wrong: A is right. Without confirming, nothing changes.
	fix := url.Values{"body": {"Pick B"}, "option": {"A", "B", "", ""}, "answer": {"0"}, "marks": {"2"}}
	_, _, loc := h.do(&teacher, "POST", "/assessments/"+id+"/questions/"+obj.ID, fix)
	mustContain(t, "without force", loc, "Use+Correct")
	if got := scoreOf(t, h, attempt); got != 19 {
		t.Fatalf("score after an unconfirmed correction: %v", got)
	}
	fix.Set("force", "1")
	_, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/questions/"+obj.ID, fix)
	mustContain(t, "correction", loc, "Correction+saved", "#q-"+obj.ID)
	if got := scoreOf(t, h, attempt); got != 21 { // now right, and worth 2
		t.Fatalf("score after the correction: %v, want 21", got)
	}

	// A theory question's marks cut below a mark given: the mark follows.
	_, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/questions/"+theory[0].ID, url.Values{
		"body": {"Explain 10"}, "marks": {"7"}, "force": {"1"}})
	mustContain(t, "theory correction", loc, "Correction+saved")
	if got := scoreOf(t, h, attempt); got != 20 { // 2 + 7 + 6 + 5
		t.Fatalf("score after cutting the marks: %v, want 20", got)
	}

	// Details: only after confirming.
	code, _, loc := h.do(&teacher, "GET", "/assessments/"+id+"/details", nil)
	if code != http.StatusSeeOther || !strings.HasSuffix(loc, "/details?force=1") {
		t.Fatalf("details while live: %d %s", code, loc)
	}
	_, page, _ = h.do(&teacher, "GET", "/assessments/"+id+"/details?force=1", nil)
	mustContain(t, "details form", page, "Correct details", "Students can already start", `name="confirm"`)
	details := url.Values{"title": {"Terminal exam (corrected)"}, "kind": {"exam"}, "subject": {"Basic Science"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"60"}, "duration": {"30"},
		"opens_at": {h.now.Add(-10 * time.Minute).Format(formTime)}, "closes_at": {h.now.Add(2 * time.Hour).Format(formTime)},
		"force": {"1"}}
	code, page, _ = h.do(&teacher, "POST", "/assessments/"+id+"/details", details)
	expect(t, "details without confirming", code, http.StatusUnprocessableEntity)
	mustContain(t, "details without confirming", page, "Tick this to save")
	details.Set("confirm", "on")
	code, page, loc = h.do(&teacher, "POST", "/assessments/"+id+"/details", details)
	if !strings.Contains(loc, "Details+saved") {
		i := strings.Index(page, "error")
		t.Fatalf("details corrected: %d %q %s", code, loc, page[max(0, i-200):min(len(page), i+600)])
	}
	a, _ := h.store.Assessment(t.Context(), id)
	if a.Title != "Terminal exam (corrected)" {
		t.Fatalf("title: %q", a.Title)
	}
}

// Updating Exams while an exam is live needs "Update anyway".
func TestUpdateWhileAnExamIsLive(t *testing.T) {
	h := newHarness(t)
	liveExamWithTheory(t, h)
	srv := &Server{store: h.store, now: func() time.Time { return h.now },
		settings: &Settings{Version: "dev", Relaunch: func() { t.Error("relaunched") }}}
	install := func(form url.Values) string {
		r := httptest.NewRequest("POST", "/settings/updates/install", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		srv.installUpdate(w, r, &teacher)
		return w.Header().Get("Location")
	}
	mustContain(t, "update while live", install(url.Values{}), "is+live", "Update+anyway", "#updates")
	// Forced, it goes on to update (a development build stops there).
	mustContain(t, "forced update", install(url.Values{"force": {"1"}}), "development+build")
}

// A theory group can ask for any N of its questions too, and a section's
// "answer any" then applies on top.
func TestGroupAnswerAny(t *testing.T) {
	h := newHarness(t)
	t0 := h.now
	local := func(d time.Duration) string { return t0.Add(d).Format(formTime) }
	_, _, loc := h.do(&teacher, "POST", "/assessments", url.Values{
		"title": {"Comprehension test"}, "kind": {"exam"}, "subject": {"Basic Science"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"60"}, "duration": {"30"},
		"opens_at": {local(time.Hour)}, "closes_at": {local(3 * time.Hour)}})
	id := strings.TrimPrefix(loc, "/assessments/")
	h.do(&teacher, "POST", "/assessments/"+id+"/questions", url.Values{"kind": {"theory"}, "body": {"Essay"}, "marks": {"10"}})
	_, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/groups", url.Values{
		"kind": {"theory"}, "title": {"Comprehension 1"}, "description": {"<p>Read this.</p>"}})
	gid := loc[strings.Index(loc, "#g-")+3:]
	for _, body := range []string{"One", "Two", "Three"} {
		h.do(&teacher, "POST", "/assessments/"+id+"/questions", url.Values{
			"kind": {"theory"}, "body": {body}, "marks": {"5"}, "group": {gid}})
	}
	qs, _ := h.store.Questions(t.Context(), id)
	if len(qs) != 4 {
		t.Fatalf("%d questions", len(qs))
	}
	total := func() float64 {
		a, _ := h.store.Assessment(t.Context(), id)
		return a.TotalMarks
	}

	// In the draft: any 2 of the group's 3.
	_, page, _ := h.do(&teacher, "GET", "/assessments/"+id, nil)
	mustContain(t, "builder", page, `action="/assessments/`+id+`/groups/`+gid+`/answer"`, "Any 2 of 3")
	_, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/groups/"+gid+"/answer", url.Values{"answer": {"2"}})
	mustContain(t, "set group", loc, "any+2+of+the+3+questions+in+Comprehension+1", "#g-"+gid)
	if got := total(); got != 20 {
		t.Fatalf("total with the group's any 2: %v, want 20", got)
	}
	_, page, _ = h.do(&teacher, "GET", "/assessments/"+id, nil)
	mustContain(t, "builder after", page, "Answer any 2 of 3 · each student's best 2 count",
		"Students see: <span class=\"font-medium text-fg\">Answer question 1 and any 2 in Comprehension 1.</span>")

	h.do(&teacher, "POST", "/assessments/"+id+"/status", url.Values{"action": {"schedule"}})
	h.now = t0.Add(70 * time.Minute)
	h.do(&amina, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	_, body, _ := h.do(&amina, "GET", "/take/"+id, nil)
	mustContain(t, "exam page", body, `data-group="`+gid+`" data-group-answer="2"`, "answer any 2 of 3",
		"Answer question 1 and any 2 in Comprehension 1.", "data-instruction")
	mustNotContain(t, "exam page", body, "Section · Theory · answer any")
	attempt := attemptID(body)
	answers := url.Values{}
	for _, q := range qs {
		answers.Set("t_"+q.ID, "<p>An answer</p>")
	}
	h.do(&amina, "POST", "/attempts/"+attempt+"/submit", answers)
	marks := url.Values{}
	for _, q := range qs {
		m := map[string]string{"Essay": "8", "One": "5", "Two": "3", "Three": "4"}[strings.TrimSuffix(strings.TrimPrefix(q.Body, "<p>"), "</p>")]
		marks.Set("score_"+q.ID, m)
	}
	h.do(&teacher, "POST", "/marking/"+id+"/"+attempt, marks)
	if got := scoreOf(t, h, attempt); got != 17 { // 8 + the group's best 2 (5 + 4)
		t.Fatalf("score: %v, want 17", got)
	}

	// While live, the group can be corrected (after confirming), not moved.
	_, page, _ = h.do(&teacher, "GET", "/assessments/"+id, nil)
	mustContain(t, "builder while live", page, "Correct group")
	mustNotContain(t, "builder while live", page, "/groups/"+gid+"/move")
	_, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/groups/"+gid, url.Values{"title": {"Passage 1"}, "description": {"<p>Read this.</p>"}})
	mustContain(t, "group edit without confirming", loc, "Use+Correct")
	_, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/groups/"+gid, url.Values{"title": {"Passage 1"}, "description": {"<p>Read this.</p>"}, "force": {"1"}})
	mustContain(t, "group corrected", loc, "Group+corrected")
	if g, _ := h.store.Group(t.Context(), id, gid); g.Title != "Passage 1" {
		t.Fatalf("group title: %q", g.Title)
	}
	code, _, _ := h.do(&teacher, "POST", "/assessments/"+id+"/groups/"+gid+"/move", url.Values{"dir": {"up"}})
	expect(t, "moving a group while live", code, 409)

	// The section then asks for any 2 (counting the group's answers as
	// questions): 8 + 5. The total: 10 + 5.
	h.do(&teacher, "POST", "/assessments/"+id+"/theory-answer", url.Values{"answer": {"2"}})
	if got := scoreOf(t, h, attempt); got != 13 {
		t.Fatalf("score with the section's any 2 too: %v, want 13", got)
	}
	if got := total(); got != 15 {
		t.Fatalf("total with both: %v, want 15", got)
	}

	// Back to all of the group (while live, after confirming in the page).
	h.do(&teacher, "POST", "/assessments/"+id+"/theory-answer", url.Values{"answer": {"0"}})
	h.do(&teacher, "POST", "/assessments/"+id+"/groups/"+gid+"/answer", url.Values{"answer": {"0"}})
	if got := scoreOf(t, h, attempt); got != 20 {
		t.Fatalf("score with everything counted: %v, want 20", got)
	}
	if got := total(); got != 25 {
		t.Fatalf("total with everything: %v, want 25", got)
	}
}
