package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.0.10", "1.0.9", true},
		{"1.0.9", "1.0.10", false},
		{"1.1.0", "1.0.99", true},
		{"v1.0.5", "1.0.4", true},
		{"1.0.4", "1.0.4", false},
		{"1.0.5", "dev", false},
		{"1.0.5", "", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// A fake GitHub: the latest release with this system's build and its sums.
func fakeGitHub(t *testing.T, program []byte, sum string) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + Repo + "/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v1.0.42","body":"Faster marking","html_url":"x","published_at":"2026-11-30T10:00:00Z",
				"assets":[{"name":%q,"browser_download_url":"%s/dl/program"},{"name":"SHA256SUMS","browser_download_url":"%s/dl/sums"}]}`,
				AssetName(), srv.URL, srv.URL)
		case "/dl/program":
			w.Write(program)
		case "/dl/sums":
			fmt.Fprintf(w, "%s  %s\n%s  aes-other\n", sum, AssetName(), strings.Repeat("0", 64))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestAndChecksum(t *testing.T) {
	program := []byte("new program")
	h := sha256.Sum256(program)
	srv := fakeGitHub(t, program, hex.EncodeToString(h[:]))
	API = srv.URL
	defer func() { API = "https://api.github.com" }()

	r, err := Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "1.0.42" || r.Notes != "Faster marking" {
		t.Fatalf("release %+v", r)
	}
	sum, err := checksum(context.Background(), r)
	if err != nil || sum != hex.EncodeToString(h[:]) {
		t.Fatalf("checksum %q, %v", sum, err)
	}
	path := t.TempDir() + "/aes.new"
	if err := download(context.Background(), r.asset, path, sum); err != nil {
		t.Fatal(err)
	}
	// A tampered download is refused.
	if err := download(context.Background(), r.asset, path, strings.Repeat("a", 64)); err == nil {
		t.Fatal("a download that doesn't match its checksum was accepted")
	}
}
