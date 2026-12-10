package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
)

// A tiny JPEG header is enough for the server, which only checks the type.
var jpeg = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x42}, 64)...)

// post sends a raw body as user and returns the status and body.
func (h *harness) post(user *auth.User, path, contentType string, body []byte) (int, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if user != nil {
		req.AddCookie(newCookie(h, user))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (h *harness) get(user *auth.User, path string) (int, []byte, string) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+path, nil)
	if user != nil {
		req.AddCookie(newCookie(h, user))
	}
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, res.Header.Get("Content-Type")
}

func TestCameraSoundAndScreenMonitoring(t *testing.T) {
	h := newHarness(t)
	t0 := h.now
	local := func(d time.Duration) string { return t0.Add(d).Format(formTime) }
	create := func(title string, proctoring bool) string {
		f := url.Values{
			"title": {title}, "kind": {"exam"}, "subject": {"Basic Science"},
			"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"60"}, "duration": {"30"},
			"opens_at": {local(time.Hour)}, "closes_at": {local(2 * time.Hour)},
		}
		if proctoring {
			f.Set("proctoring", "on")
		}
		_, _, loc := h.do(&teacher, "POST", "/assessments", f)
		id := strings.TrimPrefix(loc, "/assessments/")
		h.do(&teacher, "POST", "/assessments/"+id+"/questions", url.Values{
			"kind": {"objective"}, "body": {"Pick B"}, "option": {"A", "B", "", ""}, "answer": {"1"}, "marks": {"1"}})
		h.do(&teacher, "POST", "/assessments/"+id+"/status", url.Values{"action": {"schedule"}})
		return id
	}
	id := create("Monitored exam", true)
	plain := create("Plain test", false)
	_, body, _ := h.do(&teacher, "GET", "/assessments/"+id, nil)
	mustContain(t, "builder", body, "Camera, sound and screen", "Video clips on alerts · kept 30 days")

	h.now = t0.Add(70 * time.Minute)

	// The start page explains it and keeps Start locked until the check passes.
	_, body, _ = h.do(&amina, "GET", "/take/"+id, nil)
	mustContain(t, "start page", body, "This exam uses your camera, microphone and screen",
		"a short video of your camera (with sound) and of your screen is kept", "30 days after the exam closes", "data-proctor-check", "disabled data-proctor-gate", "/static/proctor.js")
	_, body, _ = h.do(&amina, "GET", "/take/"+plain, nil)
	if strings.Contains(body, "data-proctor") {
		t.Fatal("an exam without monitoring asks for the camera")
	}

	_, _, loc := h.do(&amina, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	if loc != "/take/"+id+"?shared=1" {
		t.Fatalf("start went to %q, want the exam with sharing", loc)
	}
	_, body, _ = h.do(&amina, "GET", "/take/"+id+"?shared=1", nil)
	mustContain(t, "exam page", body, `data-proctor data-monitored="false"`, "Share and continue")
	attempt := attemptID(body)

	// Coming back to it (a reload, or from My exams): the start page again,
	// to share before continuing, without the rules to tick.
	_, body, _ = h.do(&amina, "GET", "/take/"+id, nil)
	mustContain(t, "continue page", body, "In progress", "Share your camera, microphone and screen again",
		"data-proctor-check", "disabled data-proctor-gate>Continue exam", "Before you continue", "/static/proctor.js")
	mustNotContain(t, "continue page", body, `name="agree"`, "data-exam")
	_, _, loc = h.do(&amina, "POST", "/take/"+id+"/start", url.Values{})
	if loc != "/take/"+id+"?shared=1" {
		t.Fatalf("continue went to %q, want the exam with sharing", loc)
	}
	// An exam without monitoring goes straight back in.
	_, _, loc = h.do(&amina, "POST", "/take/"+plain+"/start", url.Values{"agree": {"on"}})
	expect(t, "plain start", len(loc), len("/take/"+plain))
	_, body, _ = h.do(&amina, "GET", "/take/"+plain, nil)
	mustContain(t, "plain exam, back again", body, "data-exam")
	ping := func(path string) int { code, _ := h.post(&amina, path, "application/json", nil); return code }

	// Monitoring alerts only on monitored exams, and only known ones.
	h.do(&amina, "POST", "/take/"+plain+"/start", url.Values{"agree": {"on"}})
	_, plainBody, _ := h.do(&amina, "GET", "/take/"+plain, nil)
	expect(t, "noise on a plain exam", ping("/attempts/"+attemptID(plainBody)+"/ping?event=noise"), 400)
	expect(t, "unknown event", ping("/attempts/"+attempt+"/ping?event=hacked"), 400)

	// Not sharing yet: the invigilator sees it.
	_, body, _ = h.do(&teacher, "GET", "/monitor/"+id+"/live", nil)
	mustContain(t, "monitor before sharing", body, "Not sharing camera, mic or screen")

	// The check-in tells the exam screen how long is left, so time added
	// shows without reloading.
	left := func() int {
		code, b := h.post(&amina, "/attempts/"+attempt+"/ping", "application/json", nil)
		var st struct {
			SecondsLeft int  `json:"seconds_left"`
			Open        bool `json:"open"`
		}
		if code != 200 || json.Unmarshal(b, &st) != nil || !st.Open {
			t.Fatalf("check-in: %d %s", code, b)
		}
		return st.SecondsLeft
	}
	before := left()
	h.do(&teacher, "POST", "/monitor/"+id+"/time", url.Values{"minutes": {"10"}})
	if got := left(); got != before+600 {
		t.Fatalf("after adding 10 minutes: %d seconds left, was %d", got, before)
	}

	// Sharing starts; a start photo; then noise with a photo of the student
	// and of the screen.
	expect(t, "monitoring on", ping("/attempts/"+attempt+"/ping?event=monitoring_on"), 204)
	snap := func(source, reason string, img []byte) int {
		code, _ := h.post(&amina, fmt.Sprintf("/attempts/%s/snapshot?source=%s&reason=%s", attempt, source, reason), "image/jpeg", img)
		return code
	}
	expect(t, "not a jpeg", snap("camera", "start", []byte("<svg>")), 400)
	expect(t, "bad reason", snap("camera", "because", jpeg), 400)
	expect(t, "too big", snap("camera", "start", append(jpeg, make([]byte, 500<<10)...)), 400)
	expect(t, "start photo", snap("camera", "start", jpeg), 204)
	expect(t, "noise", ping("/attempts/"+attempt+"/ping?event=noise"), 204)
	expect(t, "noise photo", snap("camera", "noise", jpeg), 204)
	expect(t, "noise screen", snap("screen", "noise", jpeg), 204)
	// Sound from the noise: WebM, Ogg or MP4, only on monitored exams.
	webm := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, bytes.Repeat([]byte{0x42}, 64)...)
	clip := func(attempt, reason string, audio []byte) int {
		code, _ := h.post(&amina, fmt.Sprintf("/attempts/%s/recording?reason=%s", attempt, reason), "audio/webm", audio)
		return code
	}
	expect(t, "not audio", clip(attempt, "noise", jpeg), 400)
	expect(t, "bad reason", clip(attempt, "start", webm), 400)
	expect(t, "sound on a plain exam", clip(attemptID(plainBody), "noise", webm), 400)
	expect(t, "sound before", clip(attempt, "noise", webm), 204)
	expect(t, "sound after", clip(attempt, "noise", webm), 204)
	// Video of the camera (with its sound) and of the screen, before and
	// after the alert.
	video := func(source, reason string, media []byte) int {
		code, _ := h.post(&amina, fmt.Sprintf("/attempts/%s/recording?source=%s&reason=%s", attempt, source, reason), "video/webm", media)
		return code
	}
	camBefore := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, bytes.Repeat([]byte{0x43}, 64)...)
	expect(t, "unknown source", video("microwave", "noise", webm), 400)
	expect(t, "ogg isn't video", video("camera", "noise", []byte("OggS....")), 400)
	expect(t, "too big", video("camera", "noise", append(webm, make([]byte, maxRecording)...)), 400)
	expect(t, "camera before", video("camera", "noise", camBefore), 204)
	expect(t, "camera after", video("camera", "noise", webm), 204)
	expect(t, "screen before", video("screen", "noise", webm), 204)
	expect(t, "screen after", video("screen", "noise", webm), 204)
	expect(t, "screen stopped", ping("/attempts/"+attempt+"/ping?event=screen_off"), 204)

	_, body, _ = h.do(&amina, "GET", "/take/"+id+"?shared=1", nil)
	mustContain(t, "exam page after sharing", body, `data-monitored="true"`)

	_, body, _ = h.do(&teacher, "GET", "/monitor/"+id+"/live", nil)
	mustContain(t, "monitor", body, "Talking or noise 1×", "Stopped sharing 1×", "Evidence · 3 photos · 6 clips",
		"Not sharing camera, mic or screen")
	// Shared again (say after reconnecting): the monitor shows it.
	expect(t, "sharing again", ping("/attempts/"+attempt+"/ping?event=monitoring_on"), 204)
	_, body, _ = h.do(&teacher, "GET", "/monitor/"+id+"/live", nil)
	mustContain(t, "monitor after sharing again", body, "Sharing camera, mic and screen", "Stopped sharing 1×",
		"/monitor/"+id+"/students/"+attempt+"?watch=1\">Watch live")
	mustNotContain(t, "monitor after sharing again", body, "Not sharing")

	code, body, _ := h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempt, nil)
	expect(t, "evidence", code, 200)
	mustContain(t, "evidence", body, "Amina Okafor", "Start of the exam", "Talking or noise", "Screen sharing stopped",
		"Camera photo of the student", "Photo of the student's screen", "deleted when their score is sent",
		`src="/recordings/`, `data-evidence="/monitor/`+id+`/students/`+attempt+`/live"`,
		"<video", "Camera and sound", "Before · ", "After · ", `data-parts="/recordings/`, "Live view", "Watch live")
	mustNotContain(t, "evidence while writing", body, "Delete all evidence")
	// The camera clip plays before then after, and comes with its type.
	cam := body[strings.Index(body, `<video`):]
	cam = cam[strings.Index(cam, `src="`)+len(`src="`):]
	cam = cam[:strings.Index(cam, `"`)]
	if code, got, kind := h.get(&teacher, cam); code != 200 || kind != "video/webm" || !bytes.Equal(got, camBefore) {
		t.Errorf("camera clip for the teacher: %d %s %d bytes", code, kind, len(got))
	}
	sound := body[strings.Index(body, `<audio`):]
	sound = sound[strings.Index(sound, `src="/recordings/`)+len(`src="`):]
	sound = sound[:strings.Index(sound, `"`)]
	code, got, kind := h.get(&teacher, sound)
	if code != 200 || kind != "audio/webm" || !bytes.Equal(got, webm) {
		t.Errorf("recording for the teacher: %d %s %d bytes", code, kind, len(got))
	}
	if code, _, _ := h.get(&amina, sound); code != 403 {
		t.Errorf("recording for a student: %d", code)
	}
	if code, _, _ := h.get(&other, sound); code != 404 {
		t.Errorf("recording for another school: %d", code)
	}
	// The refresh brings new evidence in.
	_, live, _ := h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempt+"/live", nil)
	if strings.Count(live, `src="/recordings/`) != 4 || strings.Contains(live, "<html") {
		t.Fatalf("evidence refresh: %s", live)
	}
	// One recording erased; "delete all" waits until they've finished.
	_, _, loc = h.do(&teacher, "POST", strings.Replace(sound, "/recordings/", "/evidence/recording/", 1)+"/delete", url.Values{})
	mustContain(t, "recording deleted", loc, "Clip+deleted")
	_, _, loc = h.do(&other, "POST", "/evidence/photo/1/delete", url.Values{})
	_, live, _ = h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempt+"/live", nil)
	if strings.Count(live, `src="/recordings/`) != 3 || strings.Count(live, `src="/snapshots/`) != 3 {
		t.Fatalf("after deleting a recording (and another school trying a photo): %s", live)
	}
	_, _, loc = h.do(&teacher, "POST", "/monitor/"+id+"/students/"+attempt+"/delete", url.Values{})
	mustContain(t, "delete all while writing", loc, "still+writing")
	img := body[strings.Index(body, `src="/snapshots/`)+len(`src="`):]
	img = img[:strings.Index(img, `"`)]

	code, got, kind = h.get(&teacher, img)
	if code != 200 || kind != "image/jpeg" || !bytes.Equal(got, jpeg) {
		t.Errorf("photo for the teacher: %d %s %d bytes", code, kind, len(got))
	}
	if code, _, _ := h.get(&amina, img); code != 403 {
		t.Errorf("photo for a student: %d", code)
	}
	if code, _, _ := h.get(&other, img); code != 404 {
		t.Errorf("photo for another school: %d", code)
	}

	// Live view: nothing until an invigilator looks; then the exam screen
	// is told, and its pictures are shown (never kept).
	view := func(user *auth.User, source string) (int, []byte) {
		code, b, _ := h.get(user, "/monitor/"+id+"/students/"+attempt+"/view/"+source)
		return code, b
	}
	send := func(attempt, source string, img []byte) (int, bool) {
		code, b := h.post(&amina, "/attempts/"+attempt+"/live?source="+source, "image/jpeg", img)
		var st struct {
			Watching bool `json:"watching"`
		}
		json.Unmarshal(b, &st)
		return code, st.Watching
	}
	if code, w := send(attempt, "camera", nil); code != 200 || w {
		t.Fatalf("before anyone looks: %d watching=%v", code, w)
	}
	if code, _ := view(&teacher, "camera"); code != 204 {
		t.Fatalf("live view before a picture: %d", code)
	}
	if code, w := send(attempt, "camera", jpeg); code != 200 || !w {
		t.Fatalf("while watched: %d watching=%v", code, w)
	}
	if code, b := view(&teacher, "camera"); code != 200 || !bytes.Equal(b, jpeg) {
		t.Fatalf("live camera: %d %d bytes", code, len(b))
	}
	if code, _ := view(&teacher, "screen"); code != 204 {
		t.Fatalf("live screen before a picture: %d", code)
	}
	if code, _ := send(attempt, "camera", []byte("<svg>")); code != 400 {
		t.Fatalf("live picture that isn't a JPEG: %d", code)
	}
	if code, _ := send(attempt, "mic", jpeg); code != 400 {
		t.Fatalf("live picture of something else: %d", code)
	}
	if code, _ := send(attemptID(plainBody), "camera", jpeg); code != 400 {
		t.Fatalf("live picture on a plain exam: %d", code)
	}
	if code, _ := view(&amina, "camera"); code != 403 {
		t.Fatalf("live view for a student: %d", code)
	}
	if code, _ := view(&other, "camera"); code != 404 {
		t.Fatalf("live view for another school: %d", code)
	}
	// Nobody looks for a while: the exam screen stops, and old pictures
	// aren't shown.
	h.now = h.now.Add(20 * time.Second)
	if code, w := send(attempt, "camera", nil); code != 200 || w {
		t.Fatalf("after nobody looked: %d watching=%v", code, w)
	}
	if code, _ := view(&teacher, "camera"); code != 204 {
		t.Fatalf("an old live picture: %d", code)
	}

	// Photos come only while writing.
	h.do(&amina, "POST", "/attempts/"+attempt+"/submit", url.Values{})
	expect(t, "photo after submitting", snap("camera", "noise", jpeg), 409)

	// 30 days after closing, photos and alerts go; the answers stay. (The
	// cleanup deletes what closed before "now minus KeepEvidence".)
	snaps, events, err := h.store.Purge(t.Context(), t0.Add(2*time.Hour+29*24*time.Hour).Add(-KeepEvidence))
	if err != nil || snaps != 0 || events != 0 {
		t.Fatalf("purge before 30 days: %d photos, %d alerts, %v", snaps, events, err)
	}
	snaps, events, err = h.store.Purge(t.Context(), t0.Add(2*time.Hour+31*24*time.Hour).Add(-KeepEvidence))
	if err != nil || snaps != 8 || events < 3 { // 3 photos, 1 sound clip and 4 video clips
		t.Fatalf("purge after 30 days: %d photos, %d alerts, %v", snaps, events, err)
	}
	_, body, _ = h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempt, nil)
	mustContain(t, "evidence after purge", body, "No alerts or clips")
	_, body, _ = h.do(&teacher, "GET", "/assessments/"+id+"/submissions", nil)
	mustContain(t, "results after purge", body, "Amina Okafor", "Submitted")
}

// Once a student's score is on their report, their photos, recordings and
// alerts are deleted; staff can also delete them once they've finished.
func TestEvidenceGoesWithTheScores(t *testing.T) {
	h := newHarness(t)
	t0 := h.now
	local := func(d time.Duration) string { return t0.Add(d).Format(formTime) }
	_, _, loc := h.do(&teacher, "POST", "/assessments", url.Values{
		"title": {"Monitored"}, "kind": {"exam"}, "subject": {"Basic Science"}, "proctoring": {"on"},
		"class": {"class-2a"}, "term": {"term-1"}, "report_marks": {"60"}, "duration": {"30"},
		"opens_at": {local(time.Hour)}, "closes_at": {local(2 * time.Hour)}})
	id := strings.TrimPrefix(loc, "/assessments/")
	h.do(&teacher, "POST", "/assessments/"+id+"/questions", url.Values{
		"kind": {"objective"}, "body": {"Pick B"}, "option": {"A", "B", "", ""}, "answer": {"1"}, "marks": {"1"}})
	h.do(&teacher, "POST", "/assessments/"+id+"/status", url.Values{"action": {"schedule"}})

	// The menu counts the exam while it's open.
	h.now = t0.Add(70 * time.Minute)
	_, page, _ := h.do(&teacher, "GET", "/monitor", nil)
	mustContain(t, "menu while open", page, `data-menu-count
    ><span class="sr-only">, </span>1<span class="sr-only"> open now</span>`)

	webm := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, bytes.Repeat([]byte{0x42}, 64)...)
	var attempts []string
	for _, st := range []*auth.User{&amina, &tobi} {
		h.do(st, "POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
		_, body, _ := h.do(st, "GET", "/take/"+id+"?shared=1", nil)
		at := attemptID(body)
		attempts = append(attempts, at)
		h.post(st, "/attempts/"+at+"/ping?event=noise", "application/json", nil)
		h.post(st, "/attempts/"+at+"/snapshot?source=camera&reason=noise", "image/jpeg", jpeg)
		expect(t, "recording", func() int {
			c, _ := h.post(st, "/attempts/"+at+"/recording?reason=noise", "audio/webm", webm)
			return c
		}(), 204)
		h.do(st, "POST", "/attempts/"+at+"/submit", url.Values{})
	}

	// Staff delete Tobi's by hand.
	_, _, loc = h.do(&teacher, "POST", "/monitor/"+id+"/students/"+attempts[1]+"/delete", url.Values{})
	mustContain(t, "delete all", loc, "Deleted+their+clips")
	_, page, _ = h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempts[1], nil)
	mustContain(t, "after delete all", page, "No alerts or clips")
	_, page, _ = h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempts[0], nil)
	mustContain(t, "Amina's kept", page, `src="/recordings/`, `src="/snapshots/`, "Delete all evidence")

	// The exam ends; Reports counts it until the scores go out.
	h.now = t0.Add(3 * time.Hour)
	_, page, _ = h.do(&teacher, "GET", "/reports", nil)
	mustContain(t, "menu before sending", page, `1<span class="sr-only"> not sent</span>`)
	code, _, _ := h.do(&teacher, "POST", "/assessments/"+id+"/publish", url.Values{})
	expect(t, "send scores", code, 303)
	_, page, _ = h.do(&teacher, "GET", "/monitor/"+id+"/students/"+attempts[0], nil)
	mustContain(t, "after sending", page, "No alerts or clips")
	_, page, _ = h.do(&teacher, "GET", "/reports", nil)
	mustNotContain(t, "menu after sending", page, "not sent</span>", "open now</span>")
}
