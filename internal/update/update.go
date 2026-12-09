// Package update keeps Exams up to date from its GitHub releases. Every push
// to master that passes the tests is published as a release (see
// .github/workflows/release.yml) with a build for each system and a
// SHA256SUMS file. Exams checks the latest release, and an administrator
// can install it from Settings: the new program is downloaded, checked
// against SHA256SUMS, and put in place of the running one, which then
// restarts.
package update

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Repo is where releases are published.
const Repo = "penlumen/penlumen.aes"

// maxDownload is the largest program accepted.
const maxDownload = 200 << 20

// API is GitHub's API; tests (and AES_UPDATE_API, or the older
// AMS_UPDATE_API, for trying an update against a local copy) point it
// elsewhere.
var API = "https://api.github.com"

func init() {
	if v := cmp.Or(os.Getenv("AES_UPDATE_API"), os.Getenv("AMS_UPDATE_API")); v != "" {
		API = strings.TrimRight(v, "/")
	}
}

var client = &http.Client{Timeout: 5 * time.Minute}

// Release is a published version of Exams.
type Release struct {
	Version   string    // e.g. 1.0.42
	Notes     string    // what changed
	URL       string    // the release page
	Published time.Time // when it was published
	asset     string    // this system's download
	sums      string    // SHA256SUMS download
	name      string    // this system's file name
}

// AssetName is the release file for this system, e.g. aes-windows-amd64.exe.
// Releases also carry the same builds under their old names
// (ams-windows-amd64.exe, …) so programs from before the rename from AMS
// to AES can still update themselves.
func AssetName() string {
	name := "aes-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// Latest is the newest release that has a build for this system.
func Latest(ctx context.Context) (Release, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, API+"/repos/"+Repo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "penlumen-exams-updater")
	res, err := client.Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("couldn't reach GitHub to check for updates: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return Release{}, errors.New("no releases have been published yet")
	}
	if res.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("GitHub answered %s while checking for updates", res.Status)
	}
	var body struct {
		Tag       string    `json:"tag_name"`
		Notes     string    `json:"body"`
		URL       string    `json:"html_url"`
		Published time.Time `json:"published_at"`
		Assets    []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&body); err != nil {
		return Release{}, fmt.Errorf("couldn't read the latest release: %w", err)
	}
	r := Release{Version: strings.TrimPrefix(body.Tag, "v"), Notes: strings.TrimSpace(body.Notes), URL: body.URL,
		Published: body.Published, name: AssetName()}
	for _, a := range body.Assets {
		switch a.Name {
		case r.name:
			r.asset = a.URL
		case "SHA256SUMS":
			r.sums = a.URL
		}
	}
	if r.asset == "" || r.sums == "" {
		return r, fmt.Errorf("release %s has no %s build", r.Version, r.name)
	}
	return r, nil
}

// Newer is true when version a is later than b (1.0.10 > 1.0.9). A
// development build ("dev", or empty) is never updated.
func Newer(a, b string) bool {
	pa, okA := parse(a)
	pb, okB := parse(b)
	if !okA || !okB {
		return false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parse(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Install downloads the release's build for this system, checks it against
// SHA256SUMS and puts it in place of the running program, keeping the old
// one as <program>.old until the next start. The caller restarts Exams.
func Install(ctx context.Context, r Release) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	want, err := checksum(ctx, r)
	if err != nil {
		return err
	}
	fresh := exe + ".new"
	if err := download(ctx, r.asset, fresh, want); err != nil {
		os.Remove(fresh)
		return err
	}
	old := exe + ".old"
	os.Remove(old)
	// A running program can be renamed (even on Windows), but not replaced.
	if err := os.Rename(exe, old); err != nil {
		os.Remove(fresh)
		return fmt.Errorf("couldn't move the running program aside (is its folder read-only?): %w", err)
	}
	if err := os.Rename(fresh, exe); err != nil {
		os.Rename(old, exe) // put it back
		os.Remove(fresh)
		return fmt.Errorf("couldn't put the new program in place: %w", err)
	}
	return nil
}

// CleanUp removes the program an update replaced (it couldn't be deleted
// while it was running).
func CleanUp() {
	if exe, err := os.Executable(); err == nil {
		os.Remove(exe + ".old")
		os.Remove(exe + ".new")
	}
}

func checksum(ctx context.Context, r Release) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, r.sums, nil)
	req.Header.Set("User-Agent", "penlumen-exams-updater")
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("couldn't download SHA256SUMS: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("SHA256SUMS: %s", res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == r.name {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no line for %s", r.name)
}

func download(ctx context.Context, url, path, want string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("User-Agent", "penlumen-exams-updater")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("couldn't download the update: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading the update: %s", res.Status)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("couldn't save the update next to the program: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, maxDownload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("downloading the update: %w", err)
	}
	if n > maxDownload {
		return errors.New("the update is too big")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New("the downloaded update doesn't match its checksum; nothing was changed")
	}
	return nil
}
