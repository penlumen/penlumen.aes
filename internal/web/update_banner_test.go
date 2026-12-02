package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/penlumen/penlumen.ams/internal/auth"
	"github.com/penlumen/penlumen.ams/internal/db"
	"github.com/penlumen/penlumen.ams/internal/update"
)

// Administrators see a banner in the sidebar when a newer Exams is out.
func TestUpdateBanner(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "penlumen_ams.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := pool.Migrate(); err != nil {
		t.Fatal(err)
	}
	app := New(Options{DB: pool, Auth: auth.New("", "", "", "", auth.NewSessions(secret, false)),
		BaseURL: "http://app.test", Location: time.UTC, Settings: &Settings{Version: "1.0.1"}})
	srv := httptest.NewServer(app.Routes())
	t.Cleanup(srv.Close)

	head := newBrowser(t, srv.URL)
	code, _, _ := head.do("POST", "/setup", url.Values{"school": {"Hilltop"}, "name": {"Mrs Head"},
		"email": {"head@hilltop.test"}, "password": {"a long password"}, "confirm": {"a long password"}})
	expect(t, "setup", code, 303)

	_, page, _ := head.do("GET", "/people", nil)
	mustNotContain(t, "up to date", page, "data-update-banner")

	app.updates.mu.Lock()
	app.updates.latest = &update.Release{Version: "1.0.2"}
	app.updates.mu.Unlock()
	_, page, _ = head.do("GET", "/people", nil)
	mustContain(t, "update out", page, `href="/settings#updates" data-update-banner`, "Update available", "Exams 1.0.2 is ready to install.")

	// Teachers don't see it.
	code, _, _ = head.do("POST", "/people", url.Values{"role": {"staff"}, "name": {"Mr Teach"}, "email": {"teach@hilltop.test"}, "password": {"teach-pass-1"}})
	expect(t, "add teacher", code, 201)
	teach := newBrowser(t, srv.URL)
	code, _, _ = teach.do("POST", "/login", url.Values{"as": {"staff"}, "name": {"teach@hilltop.test"}, "password": {"teach-pass-1"}, "return_to": {"/"}})
	expect(t, "teacher sign-in", code, 303)
	_, page, _ = teach.do("GET", "/", nil)
	mustNotContain(t, "teacher", page, "data-update-banner")
}
