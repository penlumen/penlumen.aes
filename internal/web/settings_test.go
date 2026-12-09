package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/config"
	"github.com/penlumen/penlumen.aes/internal/db"
	"github.com/penlumen/penlumen.aes/internal/store"
)

func TestIssuerFromAPIAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.school.com":             "https://api.school.com/api/v1/oidc",
		"api.school.com/":                    "https://api.school.com/api/v1/oidc",
		"http://localhost:5445/api/v1":       "http://localhost:5445/api/v1/oidc",
		"http://localhost:5445/api/v1/oidc/": "http://localhost:5445/api/v1/oidc",
	} {
		got, err := issuerFrom(in)
		if err != nil || got != want {
			t.Errorf("issuerFrom(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := issuerFrom("ftp://x"); err == nil {
		t.Error("ftp:// was accepted")
	}
}

func TestIsLocal(t *testing.T) {
	cases := []struct {
		remote, host, forwarded string
		want                    bool
	}{
		{"127.0.0.1:5000", "localhost:8080", "", true},
		{"[::1]:5000", "[::1]:8080", "", true},
		{"127.0.0.1:5000", "exams.school.com", "", false}, // a proxy on the same computer
		{"127.0.0.1:5000", "localhost:8080", "203.0.113.9", false},
		{"192.168.1.20:5000", "localhost:8080", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/setup", nil)
		r.RemoteAddr, r.Host = c.remote, c.host
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got := isLocal(r); got != c.want {
			t.Errorf("isLocal(%s via %s, forwarded %q) = %v", c.remote, c.host, c.forwarded, got)
		}
	}
}

// A new install: Penlumen School is connected from the setup page (only on
// the computer running Exams), and an administrator changes the port later.
func TestSetupAndSettingsWriteTheSettingsFile(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "penlumen_aes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := pool.Migrate(); err != nil {
		t.Fatal(err)
	}
	school := httptest.NewServer((&fakeSchool{}).handler())
	t.Cleanup(school.Close)

	file := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(file, []byte("# keep me\nAMS_ADDR=:8080\nSESSION_SECRET=abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var restarts atomic.Int32
	settings := &Settings{
		Config: config.Config{File: file, Addr: ":8080", BaseURL: "http://localhost:8080", Timezone: "UTC",
			FromEnvironment: map[string]bool{}},
		Restart: func() { restarts.Add(1) },
	}
	srv := httptest.NewServer(New(Options{DB: pool, Auth: auth.New("", "", "", "", auth.NewSessions(secret, false)),
		BaseURL: "http://localhost:8080", Location: time.UTC, Settings: settings}).Routes())
	t.Cleanup(srv.Close)
	waitRestart := func(want int32) {
		t.Helper()
		for i := 0; i < 40 && restarts.Load() < want; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		if got := restarts.Load(); got != want {
			t.Fatalf("restarted %d times, want %d", got, want)
		}
	}
	read := func() string {
		b, _ := os.ReadFile(file)
		return string(b)
	}

	b := newBrowser(t, srv.URL)
	_, body, _ := b.do("GET", "/setup?mode=connect", nil)
	mustContain(t, "setup", body, "With Penlumen School", "Test connection", "/auth/callback")

	connect := url.Values{"api": {school.URL}, "client_id": {"pl_ems_test"}, "client_secret": {"s3cret"},
		"portal_url": {"https://portal.school.test"}}

	// Not from another computer, or through a proxy.
	req, _ := http.NewRequest("POST", srv.URL+"/setup/connect", strings.NewReader(connect.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	expect(t, "connect through a proxy", res.StatusCode, http.StatusForbidden)
	if strings.Contains(read(), "SMS_CLIENT_ID") {
		t.Fatal("the settings file changed")
	}

	_, body, _ = b.do("POST", "/setup/test", connect)
	mustContain(t, "test connection", body, `"ok":true`, "Greenfield")

	code, body, _ := b.do("POST", "/setup/connect", connect)
	expect(t, "connect", code, http.StatusOK)
	mustContain(t, "connect", body, "Settings saved")
	waitRestart(1)
	mustContain(t, "settings file", read(), "# keep me", "SESSION_SECRET=abc",
		"SMS_ISSUER="+school.URL+"/api/v1/oidc", "SMS_CLIENT_ID=pl_ems_test", "SMS_CLIENT_SECRET=s3cret",
		"SMS_PORTAL_URL=https://portal.school.test")

	// (The fake restart changed nothing, so this server still runs on its
	// own.) The first administrator, then Settings.
	code, _, _ = b.do("POST", "/setup", url.Values{"school": {"Greenfield"}, "name": {"Mrs Bello"},
		"email": {"bello@school.test"}, "password": {"long enough"}, "confirm": {"long enough"}})
	expect(t, "first administrator", code, http.StatusSeeOther)
	_, body, _ = b.do("GET", "/settings", nil)
	mustContain(t, "settings", body, "Address and time", "Not connected", file,
		`action="/seb/exams.seb"`, `name="url" type="text" value="http://127.0.0.1:`, "Download Greenfield.seb", `href="seb://127.0.0.1:`, `/seb/exams.seb">Open Exams in Safe Exam Browser`, "https://github.com/safeexambrowser")

	// The administrator types the address students use; the file opens it.
	code, body, _ = b.do("GET", "/seb/exams.seb?url="+url.QueryEscape("192.168.1.20:8080/whatever"), nil)
	expect(t, "seb file for an address", code, 200)
	mustContain(t, "seb file for an address", body, "<string>http://192.168.1.20:8080/login</string>", "<string>http://192.168.1.20:8080/seb/quit</string>")
	code, body, _ = b.do("GET", "/seb/exams.seb?url="+url.QueryEscape("https://exams.school.test"), nil)
	expect(t, "seb file for https", code, 200)
	mustContain(t, "seb file for https", body, "<string>https://exams.school.test/login</string>")
	for _, bad := range []string{"ftp://x.test", "http://", "javascript:alert(1)", "http://a:b@x.test"} {
		code, _, _ = b.do("GET", "/seb/exams.seb?url="+url.QueryEscape(bad), nil)
		expect(t, "seb file for "+bad, code, 400)
	}

	code, body, _ = b.do("POST", "/settings", url.Values{"port": {"9090"}, "base_url": {"http://localhost:8080"},
		"timezone": {"Africa/Lagos"}, "action": {"save"}})
	expect(t, "save settings", code, http.StatusOK)
	mustContain(t, "save settings", body, "Settings saved")
	waitRestart(2)
	// The localhost address follows the port.
	// The file had AMS_ADDR, from before the rename: saving renamed it.
	mustContain(t, "settings file", read(), "AES_ADDR=:9090", "AES_BASE_URL=http://localhost:9090", "AES_TIMEZONE=Africa/Lagos")
	if strings.Contains(read(), "AMS_ADDR") {
		t.Error("the old AMS_ADDR line is still in the settings file")
	}

	code, body, _ = b.do("POST", "/settings", url.Values{"port": {"99999"}, "base_url": {"http://localhost:8080"},
		"timezone": {"Mars/Base"}})
	expect(t, "bad settings", code, http.StatusUnprocessableEntity)
	mustContain(t, "bad settings", body, "from 1 to 65535", "Pick a time zone")

	// While an exam is live, the connection to Penlumen School can't change.
	st := store.New(pool)
	now := time.Now()
	examID, err := st.CreateAssessment(ctx, store.Assessment{SchoolUUID: "school-1", BranchUUID: "branch-1",
		Subject: "Mathematics", Title: "Mock", Kind: "exam", CountsTowards: "examination", ReportMarks: 60,
		DurationMinutes: 30, OpensAt: now.Add(-time.Minute), ClosesAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatus(ctx, examID, []string{"draft"}, "scheduled"); err != nil {
		t.Fatal(err)
	}
	_, body, _ = b.do("GET", "/settings", nil)
	mustContain(t, "settings while live", body, "data-live-lock", "Mathematics · Mock")
	code, body, _ = b.do("POST", "/settings", url.Values{"port": {"8080"}, "base_url": {"http://localhost:8080"},
		"timezone": {"UTC"}, "portal_url": {"https://other.school.test"}, "action": {"save"}})
	expect(t, "change the portal while live", code, http.StatusUnprocessableEntity)
	mustContain(t, "change the portal while live", body, "Mathematics · Mock is live. Change the Penlumen School connection once it has closed.")
	if strings.Contains(read(), "other.school.test") {
		t.Fatal("the portal changed during a live exam")
	}
	// Other settings still save.
	code, body, _ = b.do("POST", "/settings", url.Values{"port": {"8080"}, "base_url": {"http://localhost:8080"},
		"timezone": {"Africa/Lagos"}, "action": {"save"}})
	expect(t, "save other settings while live", code, http.StatusOK)
	mustContain(t, "save other settings while live", body, "Settings saved")
}
