package web

import (
	"net/http"
	"net/http/httptest"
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

// With https:// on, people opening Exams by its network address over http://
// are sent to https://, and can get its certificate.
func TestToHTTPSAndCertificate(t *testing.T) {
	s := &Server{httpsPort: "8443", caCert: []byte("-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n")}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h := s.ToHTTPS(ok)
	for _, c := range []struct {
		method, host, path string
		header             string
		want               int
		loc                string
	}{
		{"GET", "192.168.0.101:8080", "/take/1?x=1", "", 302, "https://192.168.0.101:8443/take/1?x=1"},
		{"GET", "localhost:8080", "/", "", 204, ""},
		{"GET", "127.0.0.1:8080", "/", "", 204, ""},
		{"POST", "192.168.0.101:8080", "/login", "", 204, ""},
		{"GET", "192.168.0.101:8080", "/certificate", "", 204, ""},
		{"GET", "192.168.0.101:8080", "/certificate/exams-ca.crt", "", 204, ""},
		{"GET", "exams.school.com", "/", "X-Forwarded-Proto", 204, ""},
	} {
		r := httptest.NewRequest(c.method, "http://x"+c.path, nil)
		r.Host = c.host
		if c.header != "" {
			r.Header.Set(c.header, "https")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want || w.Header().Get("Location") != c.loc {
			t.Errorf("%s %s%s: %d %q, want %d %q", c.method, c.host, c.path, w.Code, w.Header().Get("Location"), c.want, c.loc)
		}
	}
	// Off: nothing changes.
	if (&Server{}).ToHTTPS(ok) == nil {
		t.Fatal("nil handler")
	}
}
