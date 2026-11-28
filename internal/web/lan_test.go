package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Exams opened by the school server's network address instead of
// AMS_BASE_URL: its own forms work there, other sites' still don't.
func TestOpenedByNetworkAddress(t *testing.T) {
	h := newHarness(t)
	post := func(host, origin string) int {
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/login", strings.NewReader(url.Values{"as": {"staff"}, "name": {"x@y.z"}, "password": {"wrong"}}.Encode()))
		req.Host = host
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	// A wrong password (401), not "Cross-site request refused" (403).
	expect(t, "LAN address", post("192.168.0.101:8080", "http://192.168.0.101:8080"), http.StatusUnauthorized)
	expect(t, "configured address", post("app.test", "http://app.test"), http.StatusUnauthorized)
	expect(t, "another site", post("192.168.0.101:8080", "http://evil.test"), http.StatusForbidden)
	expect(t, "another site naming us", post("evil.test", "http://192.168.0.101:8080"), http.StatusForbidden)
}

func TestOriginFor(t *testing.T) {
	s := &Server{origin: "http://localhost:8080"}
	for host, want := range map[string]string{
		"localhost:8080":     "http://localhost:8080",
		"192.168.0.101:8080": "http://192.168.0.101:8080",
		"":                   "http://localhost:8080",
	} {
		r, _ := http.NewRequest("GET", "http://x/take/1", nil)
		r.Host = host
		if got := s.originFor(r); got != want {
			t.Errorf("originFor(%q) = %q, want %q", host, got, want)
		}
	}
	r, _ := http.NewRequest("GET", "http://x/take/1", nil)
	r.Host = "10.0.0.5"
	r.Header.Set("X-Forwarded-Host", "exams.school.com")
	if got := s.originFor(r); got != "http://localhost:8080" {
		t.Errorf("behind a proxy: %q", got)
	}
}
