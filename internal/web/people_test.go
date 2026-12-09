package web

import (
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/config"
	"github.com/penlumen/penlumen.aes/internal/db"
	"github.com/penlumen/penlumen.aes/internal/store"
)

// browser signs in like a person does, keeping its cookies.
type browser struct {
	t      *testing.T
	base   string
	client *http.Client
}

func newBrowser(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: base, client: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) do(method, path string, form url.Values) (int, string, string) {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, b.base+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out), res.Header.Get("Location")
}

var shownSecret = regexp.MustCompile(`<code[^>]*>([^<]+)</code>`)

// A school with no Penlumen School: set up, add classes, terms, staff and
// students, sign in with passwords and PINs, sit an exam.
func TestStandaloneSchool(t *testing.T) {
	dbURL := config.Getenv("AES_TEST_DATABASE_URL")
	if dbURL == "" {
		dbURL = "sqlite:" + filepath.Join(t.TempDir(), "penlumen_aes.db")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := pool.Migrate(); err != nil {
		t.Fatal(err)
	}
	if pool.Dialect == db.Postgres {
		for _, q := range []string{`TRUNCATE assessments CASCADE`, `TRUNCATE users`, `TRUNCATE students`, `TRUNCATE classes`, `TRUNCATE terms`, `TRUNCATE settings`, `TRUNCATE sessions`} {
			if _, err := pool.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	sessions := auth.NewSessions(secret, false)
	srv := httptest.NewServer(New(Options{DB: pool, Auth: auth.New("", "", "", "", sessions),
		BaseURL: "http://app.test", Location: time.UTC}).Routes())
	t.Cleanup(srv.Close)

	// A new install asks for its first administrator.
	head := newBrowser(t, srv.URL)
	_, _, loc := head.do("GET", "/", nil)
	if loc != "/setup" {
		t.Fatalf("a new install went to %q, not /setup", loc)
	}
	code, page, _ := head.do("POST", "/setup", url.Values{"school": {"Hilltop"}, "name": {"Mrs Head"},
		"email": {"head@hilltop.test"}, "password": {"short"}, "confirm": {"short"}})
	expect(t, "short password", code, 422)
	mustContain(t, "short password", page, "Use at least 8 characters.")
	code, _, loc = head.do("POST", "/setup", url.Values{"school": {"Hilltop"}, "name": {"Mrs Head"},
		"email": {"Head@Hilltop.test"}, "password": {"a long password"}, "confirm": {"a long password"}})
	if code != 303 || !strings.HasPrefix(loc, "/people") {
		t.Fatalf("setup: %d to %q", code, loc)
	}
	_, _, loc = newBrowser(t, srv.URL).do("GET", "/setup", nil)
	expect(t, "setup only once", map[bool]int{true: 1}[loc == "/login"], 1)

	// Classes and terms, then a student and a teacher.
	head.do("POST", "/classes", url.Values{"name": {"Primary 5"}, "subjects": {"Mathematics\nEnglish, Science"}})
	head.do("POST", "/terms", url.Values{"session": {"2026/2027"}, "term": {"First Term"}, "current": {"on"}})
	_, page, _ = head.do("GET", "/people?tab=classes", nil)
	mustContain(t, "classes", page, "Primary 5", "Mathematics · ", "English · ", "Science · ", "no teacher yet", "Remove Primary 5")
	classID := regexp.MustCompile(`/people\?tab=students&amp;class=([0-9a-f-]{36})`).FindStringSubmatch(page)[1]

	code, page, _ = head.do("POST", "/people", url.Values{"role": {"student"}, "name": {"Bola Ade"}, "reg_number": {"hs/001"}, "class": {classID}})
	expect(t, "add student", code, 201)
	pin := shownSecret.FindStringSubmatch(page)[1]
	if !regexp.MustCompile(`^[0-9]{6}$`).MatchString(pin) {
		t.Fatalf("new PIN %q", pin)
	}
	code, page, _ = head.do("POST", "/people", url.Values{"role": {"student"}, "name": {"Copy"}, "reg_number": {"HS/001"}, "class": {classID}})
	expect(t, "same reg number", code, 422)
	mustContain(t, "same reg number", page, "Another student has this reg number.")
	code, page, _ = head.do("POST", "/people", url.Values{"role": {"staff"}, "name": {"Mr Teach"}, "email": {"teach@hilltop.test"}, "password": {"teach-pass-1"}})
	expect(t, "add teacher", code, 201)
	mustContain(t, "add teacher", page, "teach-pass-1")

	// The student signs in with reg number (any case) and PIN.
	bola := newBrowser(t, srv.URL)
	code, page, _ = bola.do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/001"}, "password": {"000000x"}})
	expect(t, "wrong PIN", code, 401)
	mustContain(t, "wrong PIN", page, "That reg number and PIN don")
	code, _, loc = bola.do("POST", "/login", url.Values{"as": {"student"}, "name": {"hs/001"}, "password": {pin}, "return_to": {"/"}})
	if code != 303 || loc != "/" {
		t.Fatalf("student sign-in: %d to %q", code, loc)
	}
	_, page, _ = bola.do("GET", "/", nil)
	mustContain(t, "student home", page, "Bola Ade", "Primary 5", "HS/001", "Hilltop")
	// Staff sign-in doesn't take a student's details, and vice versa.
	code, _, _ = newBrowser(t, srv.URL).do("POST", "/login", url.Values{"as": {"staff"}, "name": {"hs/001"}, "password": {pin}})
	expect(t, "student as staff", code, 401)

	// The same PIN for students picked on the People page.
	_, page, _ = head.do("GET", "/people?tab=students", nil)
	pickedID := regexp.MustCompile(`name="student" value="([0-9a-f-]{36})"`).FindStringSubmatch(page)[1]
	_, _, loc = head.do("POST", "/people/pins", url.Values{"student": {pickedID}, "pin": {"12"}})
	mustContain(t, "short bulk PIN", loc, "4+to+8+digits")
	_, _, loc = head.do("POST", "/people/pins", url.Values{"student": {pickedID}, "pin": {"5678"}})
	mustContain(t, "bulk PIN", loc, "PIN+set+for+1+student")
	code, _, _ = bola.do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/001"}, "password": {"5678"}})
	expect(t, "sign in with the bulk PIN", code, 303)

	// One sign-in at a time: signing in on another computer signs this one out.
	other := newBrowser(t, srv.URL)
	code, _, _ = other.do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/001"}, "password": {"5678"}})
	expect(t, "sign in elsewhere", code, 303)
	_, _, loc = bola.do("GET", "/", nil)
	_, page, _ = bola.do("GET", loc, nil)
	mustContain(t, "signed out here", page, "Your account signed in on another computer or browser")
	code, _, _ = other.do("GET", "/", nil)
	expect(t, "newest sign-in still works", code, 200)
	code, _, _ = bola.do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/001"}, "password": {"5678"}})
	expect(t, "sign back in here", code, 303)
	pin = "5678"

	// Search: by name or reg number for students, name or email for staff.
	// Every row is on the page; those that don't match are hidden (the box
	// filters them as you type).
	_, page, _ = head.do("GET", "/people?tab=students&q=bola", nil)
	mustContain(t, "search students", page, `data-search="bola ade hs/001 " >`, "data-no-match hidden")
	_, page, _ = head.do("GET", "/people?tab=students&q=nobody", nil)
	mustContain(t, "search nobody", page, `data-search="bola ade hs/001 " hidden`, "data-no-match >Nobody matches")
	_, page, _ = head.do("GET", "/people?tab=staff&q=teach@", nil)
	mustContain(t, "search staff", page, `data-search="mr teach  teach@hilltop.test" >`, `data-search="mrs head  head@hilltop.test" hidden`)
	if strings.Contains(page, "Search</button>") {
		t.Error("the search still has a button")
	}

	// The same new password for staff picked on the People page.
	resetID := regexp.MustCompile(`name="person" value="([0-9a-f-]{36})" form="bulk-pin" aria-label="Select Mr Teach"`).FindStringSubmatch(page)[1]
	_, _, loc = head.do("POST", "/people/passwords", url.Values{"person": {resetID}, "password": {"short"}})
	mustContain(t, "short password", loc, "at+least+8")
	_, _, loc = head.do("POST", "/people/passwords", url.Values{"person": {resetID}, "password": {"fresh-start-9"}})
	mustContain(t, "reset password", loc, "Password+reset+for+1+staff+member")
	code, _, _ = newBrowser(t, srv.URL).do("POST", "/login", url.Values{"as": {"staff"}, "name": {"teach@hilltop.test"}, "password": {"fresh-start-9"}})
	expect(t, "sign in with the reset password", code, 303)

	// The teacher builds an assessment from AMS's own class and term.
	teach := newBrowser(t, srv.URL)
	code, _, _ = teach.do("POST", "/login", url.Values{"as": {"staff"}, "name": {"TEACH@hilltop.test"}, "password": {"fresh-start-9"}, "return_to": {"/"}})
	expect(t, "teacher sign-in", code, 303)
	// A teacher sets assessments only for subjects assigned to them.
	_, page, _ = teach.do("GET", "/assessments/new", nil)
	mustContain(t, "before teaching anything", page, "No subjects are assigned to you yet.")
	_, staffPage, _ := head.do("GET", "/people?tab=staff", nil)
	teachID := regexp.MustCompile(`href="/people/([0-9a-f-]{36})">Mr Teach`).FindStringSubmatch(staffPage)[1]
	code, _, _ = head.do("POST", "/classes/"+classID+"/teachers", url.Values{"teacher:Science": {teachID}, "teacher:English": {"not-staff"}})
	expect(t, "assign teachers", code, 303)
	_, page, _ = head.do("GET", "/people?tab=classes", nil)
	mustContain(t, "assigned", page, `Science · <span class="text-fg-2">Mr Teach</span>`, "English · <span class=\"text-warn\">no teacher yet")
	_, page, _ = teach.do("GET", "/assessments/new", nil)
	mustContain(t, "new assessment", page, "Primary 5", "2026/2027 First Term")
	code, _, _ = teach.do("GET", "/people", nil)
	expect(t, "teachers don't manage people", code, 403)
	_, terms, _ := head.do("GET", "/people?tab=terms", nil)
	termID := regexp.MustCompile(`/terms/([0-9a-f-]{36})/delete`).FindStringSubmatch(terms)[1]
	now := time.Now().UTC()
	code, _, loc = teach.do("POST", "/assessments", url.Values{"title": {"Weekly test"}, "kind": {"ca"}, "class": {classID},
		"subject": {"Science"}, "term": {termID},
		"report_marks": {"10"}, "duration": {"20"},
		"opens_at": {now.Add(-time.Hour).Format(formTime)}, "closes_at": {now.Add(time.Hour).Format(formTime)}})
	if code != 303 {
		t.Fatalf("create assessment: %d", code)
	}
	id := strings.TrimPrefix(loc, "/assessments/")
	teach.do("POST", "/assessments/"+id+"/questions", url.Values{"kind": {"objective"}, "body": {"3 x 4?"}, "option": {"12", "7", "", ""}, "answer": {"0"}, "marks": {"1"}})
	teach.do("POST", "/assessments/"+id+"/status", url.Values{"action": {"schedule"}})
	_, page, _ = bola.do("GET", "/", nil)
	mustContain(t, "exam listed", page, "Science · Weekly test")
	code, _, _ = bola.do("POST", "/take/"+id+"/start", url.Values{"agree": {"on"}})
	expect(t, "start", code, 303)
	// No report cards to send to: the scores export instead.
	_, page, _ = teach.do("GET", "/assessments/"+id+"/submissions", nil)
	mustContain(t, "submissions", page, "Bola Ade", "Export CSV")
	if strings.Contains(page, "Send scores to report cards") {
		t.Error("sending to report cards is offered without Penlumen School")
	}

	// A new PIN; the old one stops working. Removing her ends her session.
	_, page, _ = head.do("GET", "/people?tab=students", nil)
	bolaID := regexp.MustCompile(`href="/people/([0-9a-f-]{36})">Bola Ade`).FindStringSubmatch(page)[1]
	_, page, _ = head.do("POST", "/people/"+bolaID+"/password", url.Values{"password": {"4321"}})
	mustContain(t, "new PIN", page, ">4321<")
	code, _, _ = newBrowser(t, srv.URL).do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/001"}, "password": {pin}})
	expect(t, "old PIN", code, 401)
	head.do("POST", "/people/"+bolaID+"/delete", nil)
	_, _, loc = bola.do("GET", "/", nil)
	if code, _, _ := bola.do("GET", "/take/"+id, nil); code != 302 {
		t.Errorf("a removed student still opens the exam: %d", code)
	}
	_, page, _ = teach.do("GET", "/assessments/"+id+"/submissions", nil)
	mustContain(t, "kept after removal", page, "Bola Ade")

	// Guessing is stopped after 5 wrong tries.
	guess := newBrowser(t, srv.URL)
	for i := 0; i < 5; i++ {
		guess.do("POST", "/login", url.Values{"as": {"staff"}, "name": {"head@hilltop.test"}, "password": {"guess"}})
	}
	code, _, _ = guess.do("POST", "/login", url.Values{"as": {"staff"}, "name": {"head@hilltop.test"}, "password": {"a long password"}})
	expect(t, "too many tries", code, 429)

	// --- Import and export. ---
	code, _, loc = head.upload("/people/import", url.Values{"tab": {"students"}},
		"\uFEFFName,Reg Number,Class,PIN\n"+
			"Chi Obi,hs/010,primary 5,2468\n"+
			"Dayo Lawal,HS/011,Primary 5,\n"+
			"No Class,HS/012,Primary 9,\n"+
			"Bad Pin,HS/013,Primary 5,12\n"+
			"Twice,hs/010,Primary 5,\n")
	expect(t, "import students", code, 303)
	mustContain(t, "import students", loc, "2+added", "0+updated", "3+rows+were+skipped",
		"row+4", "Primary+9", "row+5", "4+to+8+digits", "row+6", "also+on+row+2")
	code, _, _ = newBrowser(t, srv.URL).do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/010"}, "password": {"2468"}})
	expect(t, "imported PIN", code, 303)
	// Again: the same people are updated, not added twice.
	_, _, loc = head.upload("/people/import", url.Values{"tab": {"students"}}, "name,reg_number,class,pin\nChi Obi-Eze,HS/010,Primary 5,\n")
	mustContain(t, "import again", loc, "0+added", "1+updated")
	code, _, _ = newBrowser(t, srv.URL).do("POST", "/login", url.Values{"as": {"student"}, "name": {"HS/010"}, "password": {"2468"}})
	expect(t, "empty PIN keeps it", code, 303)

	code, body, _ := head.do("GET", "/people/export?tab=students&q=hs/01", nil)
	expect(t, "export students", code, 200)
	if body != "name,reg_number,class,pin\nChi Obi-Eze,HS/010,Primary 5,\nDayo Lawal,HS/011,Primary 5,\n" {
		t.Errorf("students export:\n%s", body)
	}

	_, _, loc = head.upload("/people/import", url.Values{"tab": {"staff"}},
		"name,email,role,branches,password\nMs Office,office@hilltop.test,administrative,,office-pass-1\nMr X,x@hilltop.test,cook,,\n")
	mustContain(t, "import staff", loc, "1+added", "role+is+teacher")
	code, _, _ = newBrowser(t, srv.URL).do("POST", "/login", url.Values{"as": {"staff"}, "name": {"office@hilltop.test"}, "password": {"office-pass-1"}})
	expect(t, "imported password", code, 303)
	_, body, _ = head.do("GET", "/people/export?tab=staff", nil)
	mustContain(t, "export staff", body, "name,email,role,branches,password\n", "Ms Office,office@hilltop.test,administrative,Main,\n", "Mrs Head,head@hilltop.test,administrator,")
	code, _, _ = teach.do("GET", "/people/export?tab=staff", nil)
	expect(t, "teachers can't export people", code, 403)
}

// upload posts a CSV file as the "file" field, with other fields.
func (b *browser) upload(path string, fields url.Values, csvText string) (int, string, string) {
	b.t.Helper()
	var body strings.Builder
	mw := multipart.NewWriter(&body)
	for k, vs := range fields {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	fw, _ := mw.CreateFormFile("file", "people.csv")
	io.WriteString(fw, csvText)
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(body.String()))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out), res.Header.Get("Location")
}

// With Penlumen School: everyone synced can sign in to Exams with a PIN or
// password, also while Penlumen School is down; people it removes can't.
func TestPenlumenSchoolPeopleAndOutages(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	head := auth.User{Sub: "admin-1", Name: "Mr Head", Role: "admin", SchoolUUID: "school-1", BranchUUIDs: []string{"branch-1"}}

	// Synced people show as from Penlumen School; their details can't be
	// changed here, but their Exams PIN can be set.
	_, page, _ := h.do(&head, "GET", "/people?tab=students", nil)
	mustContain(t, "students", page, "Amina Okafor", "PLS/1042", `title="From Penlumen School (SMS)">SMS</span>`, "No PIN yet")
	code, _, _ := h.do(&head, "POST", "/people/"+amina.Sub, url.Values{"name": {"Changed"}, "reg_number": {"X"}, "class": {"class-2a"}})
	expect(t, "edit a synced student", code, 409)
	_, page, _ = h.do(&head, "POST", "/people/"+amina.Sub+"/password", url.Values{"password": {"2468"}})
	mustContain(t, "PIN set", page, ">2468<")
	code, _, _ = h.do(&teacher, "GET", "/people", nil)
	expect(t, "teachers don't manage people", code, 403)

	// Penlumen School goes down; Amina still signs in, with her PIN.
	h.school.down = true
	b := newBrowser(t, h.srv.URL)
	code, _, _ = b.do("POST", "/login", url.Values{"as": {"student"}, "name": {"pls/1042"}, "password": {"2468"}, "return_to": {"/"}})
	expect(t, "sign in while it's down", code, 303)
	_, page, _ = b.do("GET", "/", nil)
	mustContain(t, "home while it's down", page, "Amina Okafor", "JSS 2A")
	_, page, _ = h.do(&head, "POST", "/sync", nil)
	_, page, _ = h.do(&head, "GET", "/people", nil)
	mustContain(t, "sync failed", page, "couldn")

	// Added in Exams while it was down, then in Penlumen School too: one person.
	_, page, _ = h.do(&head, "POST", "/people", url.Values{"role": {"student"}, "name": {"Ngozi Eze"}, "reg_number": {"PLS/1300"}, "class": {"class-2a"}, "password": {"1357"}})
	localID := regexp.MustCompile(`action="/people/([0-9a-f-]{36})/password"`).FindStringSubmatch(page)[1]
	h.store.SyncPerson(ctx, store.Person{UUID: "student-10", Role: "student", Name: "Ngozi Eze", RegNumber: "PLS/1300", ClassUUID: "class-2a"})
	if _, err := h.store.Person(ctx, localID); err == nil {
		t.Error("the Exams copy of Ngozi is still there")
	}
	ngozi, _, err := h.store.PersonFor(ctx, true, "PLS/1300")
	if err != nil || ngozi.UUID != "student-10" || ngozi.Source != store.SourceSMS || !ngozi.HasPassword {
		t.Errorf("merged: %+v %v", ngozi, err)
	}

	// Back up, Penlumen School no longer has Tobi: he can't sign in or carry on.
	h.school.down = false
	h.school.gone = map[string]bool{"student-2": true}
	_, page, _ = h.do(&head, "POST", "/sync", nil)
	_, page, _ = h.do(&head, "GET", "/people?tab=students", nil)
	mustContain(t, "removed there", page, "Removed in Penlumen School")
	h.store.SetPassword(ctx, tobi.Sub, "x")
	code, _, _ = h.do(&tobi, "GET", "/", nil)
	if code != 200 {
		t.Fatalf("home: %d", code)
	}
	_, page, _ = h.do(&tobi, "GET", "/", nil)
	if strings.Contains(page, "Tobi Adeyemi") {
		t.Error("Tobi is still signed in after Penlumen School removed him")
	}
}

// With more than one branch, People shows each person's branch and can be
// narrowed to one; export and import follow it.
func TestPeopleByBranch(t *testing.T) {
	h := newHarness(t)
	head := auth.User{Sub: "admin-1", Name: "Mr Head", Role: "admin", SchoolUUID: "school-1", BranchUUIDs: []string{"branch-1"}}

	// One branch: no branch column or filter.
	_, page, _ := h.do(&head, "GET", "/people?tab=students", nil)
	mustNotContain(t, "one branch", page, "<th>Branch</th>", "Every branch")

	h.school.mu.Lock()
	h.school.secondBranch = true
	h.school.mu.Unlock()
	code, _, _ := h.do(&head, "POST", "/sync", url.Values{})
	expect(t, "sync", code, 303)
	_, page, _ = h.do(&head, "POST", "/people", url.Values{"role": {"student"}, "name": {"Kemi Ola"}, "reg_number": {"IK/001"}, "class": {"class-ik-2a"}, "password": {"1357"}})
	mustContain(t, "added in Ikeja", page, "Kemi Ola")

	_, page, _ = h.do(&head, "GET", "/people?tab=students", nil)
	mustContain(t, "every branch", page, "<th>Branch</th>", "Every branch", "Amina Okafor", "Kemi Ola",
		"<td>Main</td>", "<td>Ikeja</td>", ">JSS 2A · Main</option>", ">JSS 2A · Ikeja</option>")
	_, page, _ = h.do(&head, "GET", "/people?tab=students&branch=branch-2", nil)
	mustContain(t, "Ikeja only", page, "Kemi Ola", `value="branch-2" selected`, ">JSS 2A</option>", "&amp;branch=branch-2")
	mustNotContain(t, "Ikeja only", page, "Amina Okafor", "JSS 2B", "· Main")
	// A class from another branch is dropped from the filter.
	_, page, _ = h.do(&head, "GET", "/people?tab=students&branch=branch-2&class=class-2a", nil)
	mustContain(t, "other branch's class", page, "Kemi Ola")
	_, page, _ = h.do(&head, "GET", "/people?tab=staff", nil)
	mustContain(t, "staff branches", page, "<td>Main</td>")

	_, body, _ := h.do(&head, "GET", "/people/export?tab=students&branch=branch-2", nil)
	mustContain(t, "export Ikeja", body, "Kemi Ola,IK/001,JSS 2A,\n")
	mustNotContain(t, "export Ikeja", body, "Amina")

	// JSS 2A is in both branches: import needs the branch picked.
	csvText := "name,reg_number,class,pin\nSeun Ade,IK/002,JSS 2A,2468\n"
	_, _, loc := h.upload(&head, "/people/import", csvText, url.Values{"tab": {"students"}})
	mustContain(t, "ambiguous class", loc, "more+than+one+branch")
	_, _, loc = h.upload(&head, "/people/import", csvText, url.Values{"tab": {"students"}, "branch": {"branch-2"}})
	mustContain(t, "import into Ikeja", loc, "1+added", "branch=branch-2")
	_, page, _ = h.do(&head, "GET", "/people?tab=students&branch=branch-2", nil)
	mustContain(t, "imported into Ikeja", page, "Seun Ade")

	// The bulk PIN form keeps the branch.
	_, _, loc = h.do(&head, "POST", "/people/pins", url.Values{"branch": {"branch-2"}, "pin": {"1"}, "student": {"x"}})
	mustContain(t, "bulk keeps branch", loc, "branch=branch-2")
}

// People added here can be removed one at a time or picked together;
// Penlumen School's stay, and so does the person removing them.
func TestRemovePeople(t *testing.T) {
	h := newHarness(t)
	head := auth.User{Sub: "admin-1", Name: "Mr Head", Role: "admin", SchoolUUID: "school-1", BranchUUIDs: []string{"branch-1"}}
	idOf := func(name string) string {
		_, page, _ := h.do(&head, "GET", "/people?tab=students", nil)
		m := regexp.MustCompile(`href="/people/([0-9a-f-]{36})">` + name).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no %s in the list", name)
		}
		return m[1]
	}
	for i, name := range []string{"Kemi Ola", "Seun Ade", "Bayo Eze"} {
		h.do(&head, "POST", "/people", url.Values{"role": {"student"}, "name": {name}, "reg_number": {fmt.Sprintf("LOC/%d", i)}, "class": {"class-2a"}, "password": {"1357"}})
	}
	kemi, seun, bayo := idOf("Kemi Ola"), idOf("Seun Ade"), idOf("Bayo Eze")

	// Each row added here has a remove button; Penlumen School's don't.
	_, page, _ := h.do(&head, "GET", "/people?tab=students", nil)
	mustContain(t, "row remove", page, `action="/people/`+kemi+`/delete"`, `formaction="/people/delete"`)
	mustNotContain(t, "synced row", page, `action="/people/student-1/delete"`)

	// One from the list goes back to the same filtered list.
	_, _, loc := h.do(&head, "POST", "/people/"+kemi+"/delete", url.Values{"from": {"list"}, "class": {"class-2a"}, "q": {"ola"}})
	mustContain(t, "row removed", loc, "class=class-2a", "q=ola", "Kemi+Ola+removed")

	// Several at once: Penlumen School's Amina is kept.
	_, _, loc = h.do(&head, "POST", "/people/delete", url.Values{"student": {seun, bayo, "student-1"}, "class": {"class-2a"}})
	mustContain(t, "bulk removed", loc, "Removed+2+students", "1+from+Penlumen+School+was+kept", "class=class-2a")
	_, page, _ = h.do(&head, "GET", "/people?tab=students", nil)
	mustContain(t, "after removing", page, "Amina Okafor")
	mustNotContain(t, "after removing", page, "Kemi Ola", "Seun Ade", "Bayo Eze")

	// Staff: never yourself.
	_, _, loc = h.do(&head, "POST", "/people/delete", url.Values{"person": {head.Sub}})
	mustContain(t, "self", loc, "Removed+0+people", "can%27t+remove+yourself")
	code, _, _ := h.do(&teacher, "POST", "/people/delete", url.Values{"person": {"office-1"}})
	expect(t, "teachers can't remove people", code, 403)
}

// With more than one branch, the new-assessment form offers a branch, and a
// class must be in it.
func TestAssessmentFormBranch(t *testing.T) {
	h := newHarness(t)
	head := auth.User{Sub: "admin-1", Name: "Mr Head", Role: "admin", SchoolUUID: "school-1", BranchUUIDs: []string{"branch-1", "branch-2"}}

	_, page, _ := h.do(&head, "GET", "/assessments/new", nil)
	mustNotContain(t, "one branch", page, `name="branch"`)
	mustContain(t, "placeholders for CA", page, `placeholder="e.g. 40" data-kind-hint`)

	h.school.mu.Lock()
	h.school.secondBranch = true
	h.school.mu.Unlock()
	h.do(&head, "POST", "/sync", url.Values{})
	_, page, _ = h.do(&head, "GET", "/assessments/new", nil)
	mustContain(t, "branch choice", page, `name="branch" data-branch`, `<option value="branch-2" >Ikeja</option>`,
		`value="class-ik-2a" data-branch="branch-2" data-name="JSS 2A"`)

	code, page, _ := h.do(&head, "POST", "/assessments", url.Values{"title": {"Test"}, "kind": {"exam"},
		"branch": {"branch-2"}, "class": {"class-2a"}, "subject": {"Mathematics"}})
	expect(t, "class from another branch", code, 422)
	mustContain(t, "class from another branch", page, "JSS 2A isn&#39;t in Ikeja", `value="branch-2" selected`, `placeholder="e.g. 60"`)
}
