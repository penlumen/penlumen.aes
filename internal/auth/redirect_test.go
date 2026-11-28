package auth

import (
	"net/http"
	"testing"
)

// People who open Exams by the school server's network address come back
// there after signing in through Penlumen School.
func TestRedirectFor(t *testing.T) {
	a := New("", "", "", "http://localhost:8080/auth/callback", nil)
	for host, want := range map[string]string{
		"localhost:8080":     "http://localhost:8080/auth/callback",
		"192.168.0.101:8080": "http://192.168.0.101:8080/auth/callback",
	} {
		r, _ := http.NewRequest("GET", "http://x/login/portal", nil)
		r.Host = host
		if got := a.redirectFor(r); got != want {
			t.Errorf("redirectFor(%q) = %q, want %q", host, got, want)
		}
	}
	r, _ := http.NewRequest("GET", "http://x/login/portal", nil)
	r.Host = "10.0.0.5"
	r.Header.Set("X-Forwarded-Host", "exams.school.com")
	if got := a.redirectFor(r); got != "http://localhost:8080/auth/callback" {
		t.Errorf("behind a proxy: %q", got)
	}
}
