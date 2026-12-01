package web

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/penlumen/penlumen.ams/internal/auth"
)

// pngPage is a tiny PNG, standing in for a photo of a marked page.
var pngPage = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xff\xff?\x00\x05\xfe\x02\xfe\xa7\x35\x81\x84\x00\x00\x00\x00IEND\xaeB`\x82")

// postScript sends the "Record a script" form: a student, a score and pages.
func (h *harness) postScript(user *auth.User, id string, fields map[string]string, pages ...[]byte) (int, string, string) {
	h.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	for i, p := range pages {
		fw, _ := mw.CreateFormFile("script", "page"+string(rune('1'+i))+".png")
		fw.Write(p)
	}
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/assessments/"+id+"/paper", &body)
	req.Host = "app.test"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(newCookie(h, user))
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header.Get("Location")
}

// A written (paper) exam: the teacher records each student's score with
// their marked script, and sends the scores like any other.
func TestWrittenAssessment(t *testing.T) {
	h := newHarness(t)
	code, _, loc := h.do(&teacher, "POST", "/assessments", url.Values{
		"format": {"written"}, "title": {"First term exam (paper)"}, "kind": {"exam"}, "subject": {"Basic Science"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"60"}, "paper_marks": {"100"},
	})
	if code != 303 || !strings.HasSuffix(loc, "/paper") {
		t.Fatalf("create written: %d to %q", code, loc)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(loc, "/assessments/"), "/paper")
	_, body, _ := h.do(&teacher, "GET", "/assessments/"+id, nil)
	_, body, _ = h.do(&teacher, "GET", "/assessments/"+id+"/paper", nil)
	mustContain(t, "paper page", body, "Record a script", "Amina Okafor", "Tobi Adeyemi", "0 of 3 scored", "out of 100")

	// Without a score for a new student; with too high a score.
	code, body, _ = h.postScript(&teacher, id, map[string]string{"student": amina.Sub}, pngPage)
	expect(t, "no score", code, 422)
	mustContain(t, "no score", body, "Enter their score.")
	code, body, _ = h.postScript(&teacher, id, map[string]string{"student": amina.Sub, "score": "120"})
	expect(t, "too high", code, 422)
	mustContain(t, "too high", body, "from 0 to 100")
	code, body, _ = h.postScript(&teacher, id, map[string]string{"student": amina.Sub, "score": "80"}, []byte("not a picture"))
	expect(t, "not a picture", code, 422)

	code, _, loc = h.postScript(&teacher, id, map[string]string{"student": amina.Sub, "score": "80"}, pngPage, pngPage)
	expect(t, "save", code, 303)
	mustContain(t, "save notice", loc, "80+%2F+100", "2+pages+added")
	// More pages later, keeping the score.
	h.postScript(&teacher, id, map[string]string{"student": amina.Sub}, pngPage)
	_, body, _ = h.do(&teacher, "GET", "/assessments/"+id+"/paper", nil)
	mustContain(t, "after saving", body, "1 of 3 scored", "Page 3", "/images/")

	// Students don't see it unless teachers allow it.
	_, body, _ = h.do(&amina, "GET", "/", nil)
	if strings.Contains(body, "First term exam (paper)") {
		t.Fatal("a written exam showed on the student's list")
	}
	code, _, _ = h.do(&amina, "GET", "/take/"+id, nil)
	expect(t, "student script hidden", code, 404)
	code, _, _ = h.do(&amina, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	if code == 200 {
		t.Fatal("a written exam could be started")
	}

	// Sent to report cards: 80 / 100 is 48 of the 60 exam marks.
	code, _, _ = h.do(&teacher, "POST", "/assessments/"+id+"/publish", url.Values{"mode": {"append"}})
	expect(t, "publish", code, 303)
	last := h.school.scores[len(h.school.scores)-1]
	if last.Component != "examination" || last.Mode != "append" || len(last.Scores) != 1 || last.Scores[0].Score != 48 {
		t.Errorf("sent %+v", last)
	}

	// Deleted from its page: scores and scripts go.
	_, body, _ = h.do(&teacher, "GET", "/assessments/"+id+"/paper", nil)
	mustContain(t, "delete option", body, "Delete assessment", "/assessments/"+id+"/delete")
	// Without ticking "Also remove…", the sent scores stay on report cards.
	withdrawnBefore := len(h.school.withdrawn)
	code, _, loc = h.do(&teacher, "POST", "/assessments/"+id+"/delete", url.Values{"confirm": {"on"}})
	expect(t, "delete", code, 303)
	mustContain(t, "deleted", loc, "Deleted", "still+on+report+cards")
	if len(h.school.withdrawn) != withdrawnBefore {
		t.Errorf("scores were withdrawn without asking: %v", h.school.withdrawn)
	}
	code, _, _ = h.do(&teacher, "GET", "/assessments/"+id+"/paper", nil)
	expect(t, "gone", code, 404)
}

// With "Let students see their marked script", each sees their own.
func TestWrittenScriptForStudents(t *testing.T) {
	h := newHarness(t)
	_, _, loc := h.do(&teacher, "POST", "/assessments", url.Values{
		"format": {"written"}, "title": {"Paper test"}, "kind": {"ca"}, "subject": {"Basic Science"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"10"}, "paper_marks": {"20"}, "show_scripts": {"on"},
	})
	id := strings.TrimSuffix(strings.TrimPrefix(loc, "/assessments/"), "/paper")
	h.postScript(&teacher, id, map[string]string{"student": amina.Sub, "score": "15"}, pngPage)

	_, body, _ := h.do(&amina, "GET", "/", nil)
	mustContain(t, "student list", body, "Paper test", "Marked script")
	code, body, _ := h.do(&amina, "GET", "/take/"+id, nil)
	expect(t, "student script", code, 200)
	mustContain(t, "student script", body, "your marked script", "15", "/ 20", "/images/")
	// Tobi has no score: nothing for him.
	code, _, _ = h.do(&tobi, "GET", "/take/"+id, nil)
	expect(t, "unscored student", code, 404)
}

// A CA + Examination assessment: each score is split between both report
// columns in the ratio of the branch's limits (40 CA + 60 exam), and
// deleting it can withdraw both.
func TestCAPlusExamination(t *testing.T) {
	h := newHarness(t)
	form := url.Values{
		"format": {"written"}, "title": {"Term test"}, "kind": {"both"}, "subject": {"Basic Science"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"101"}, "paper_marks": {"100"},
	}
	code, body, _ := h.do(&teacher, "POST", "/assessments", form)
	expect(t, "over 40 + 60", code, 422)
	mustContain(t, "over 40 + 60", body, "from 1 to 100")

	form.Set("report_marks", "100")
	code, _, loc := h.do(&teacher, "POST", "/assessments", form)
	if code != 303 {
		t.Fatalf("create: %d", code)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(loc, "/assessments/"), "/paper")
	_, body, _ = h.do(&teacher, "GET", "/assessments/"+id+"/paper", nil)
	mustContain(t, "paper page", body, "CA &#43; examination marks")
	_, body, _ = h.do(&teacher, "GET", "/", nil)
	mustContain(t, "staff home", body, "CA &#43; Examination")

	h.postScript(&teacher, id, map[string]string{"student": amina.Sub, "score": "75"})
	before := len(h.school.scores)
	code, _, _ = h.do(&teacher, "POST", "/assessments/"+id+"/publish", url.Values{})
	expect(t, "publish", code, 303)
	sent := h.school.scores[before:]
	if len(sent) != 2 {
		t.Fatalf("sent %d batches, want 2", len(sent))
	}
	// 75 of 100: 30 CA and 45 exam.
	ca, exam := sent[0], sent[1]
	if ca.Component != "assessment" || ca.SourceID != "ams:"+id+":ca" || ca.Scores[0].Score != 30 ||
		exam.Component != "examination" || exam.SourceID != "ams:"+id+":exam" || exam.Scores[0].Score != 45 {
		t.Errorf("sent %+v and %+v", ca, exam)
	}
	_, body, _ = h.do(&teacher, "GET", "/assessments/"+id+"/submissions", nil)
	mustContain(t, "results", body, "Saved")

	code, _, _ = h.do(&teacher, "POST", "/assessments/"+id+"/delete", url.Values{"confirm": {"on"}, "withdraw": {"on"}})
	expect(t, "delete", code, 303)
	got := strings.Join(h.school.withdrawn, " ")
	mustContain(t, "withdrawn", got, "ams:"+id+":ca", "ams:"+id+":exam")
}
