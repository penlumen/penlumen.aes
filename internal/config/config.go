// Package config reads the app's settings: environment variables first, then
// a settings file (.env). The file is looked for in the working directory,
// then next to the program; a school that double-clicks aes.exe gets one
// created next to it on first run, and fills it in from the setup page.
//
// Exams was called AMS until December 2026. Its own settings are now named
// AES_*; the old AMS_* names are still read (environment and file), and
// saving a setting from the app renames its old line in the file.
package config

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/penlumen/penlumen.aes/internal/db"
)

// FileName is the settings file.
const FileName = ".env"

type Config struct {
	// Addr is where the server listens, e.g. ":8080".
	Addr string
	// HTTPSAddr is where Exams also serves https:// with its own certificate
	// (":8443" by default), so students on other computers can share their
	// camera, microphone and screen. Empty: no https://.
	HTTPSAddr string
	// BaseURL is the address people open the app at, without a trailing slash.
	BaseURL string
	// DatabaseURL is the app's own database: a SQLite file (sqlite:penlumen_aes.db,
	// the default) or Postgres (postgres://…).
	DatabaseURL string
	// SessionSecret signs sign-in cookies. At least 32 characters.
	SessionSecret string
	// SMSIssuer is Penlumen School's OpenID Connect issuer,
	// e.g. http://localhost:5445/api/v1/oidc.
	SMSIssuer string
	// ClientID and ClientSecret come from School Settings › Integrations.
	// Both empty: Exams runs on its own, with its own people and classes.
	ClientID     string
	ClientSecret string
	// Location is the school's time zone: opening and closing times are
	// typed and shown in it.
	Location *time.Location
	// Timezone is Location's name, e.g. Africa/Lagos.
	Timezone string
	// WebhookSecret verifies Penlumen School's webhooks (optional: without
	// it, changes show up within directory.TTL instead of at once).
	WebhookSecret string
	// PortalURL is Penlumen School's web app, linked from the header.
	PortalURL string

	// File is the settings file in use (it may not exist yet).
	File string
	// Created is true when the settings file was made on this start.
	Created bool
	// FromEnvironment lists settings set by environment variables: they win
	// over the file, so the settings page can't change them.
	FromEnvironment map[string]bool
}

// SecureCookies is true when the app is served over HTTPS.
func (c Config) SecureCookies() bool {
	return strings.HasPrefix(c.BaseURL, "https://")
}

// Connected is true when Penlumen School is set up.
func (c Config) Connected() bool { return c.ClientID != "" }

// Keys are the settings Exams reads.
var Keys = []string{
	"AES_ADDR", "AES_HTTPS_ADDR", "AES_BASE_URL", "AES_TIMEZONE", "SESSION_SECRET", "DATABASE_URL",
	"SMS_ISSUER", "SMS_CLIENT_ID", "SMS_CLIENT_SECRET", "SMS_WEBHOOK_SECRET", "SMS_PORTAL_URL",
}

// Legacy is a setting's name from before the rename (AES_ADDR → AMS_ADDR),
// or "" for settings whose names didn't change.
func Legacy(name string) string {
	if rest, ok := strings.CutPrefix(name, "AES_"); ok {
		return "AMS_" + rest
	}
	return ""
}

// Getenv reads an environment variable, falling back to its AMS_ name.
func Getenv(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if old := Legacy(name); old != "" {
		return os.Getenv(old)
	}
	return ""
}

// Load reads the settings. With no settings file anywhere (and no
// SESSION_SECRET in the environment) it creates one next to the program,
// with a random session secret, so the first double-click just works.
func Load() (Config, error) {
	file := Find()
	values, err := readFile(file)
	if err != nil {
		return Config{}, err
	}
	created := false
	if values == nil && os.Getenv("SESSION_SECRET") == "" {
		if err := create(file); err != nil {
			return Config{}, fmt.Errorf("couldn't create the settings file %s: %w", file, err)
		}
		created = true
		if values, err = readFile(file); err != nil {
			return Config{}, err
		}
	}

	fromEnv := map[string]bool{}
	get := func(name, fallback string) string {
		names := []string{name}
		if old := Legacy(name); old != "" {
			names = append(names, old)
		}
		for _, n := range names {
			if v, ok := os.LookupEnv(n); ok && v != "" {
				fromEnv[name] = true
				return v
			}
		}
		for _, n := range names {
			if v := values[n]; v != "" {
				return v
			}
		}
		return fallback
	}
	cfg := Config{
		Addr:            get("AES_ADDR", ":8080"),
		HTTPSAddr:       get("AES_HTTPS_ADDR", ":8443"),
		BaseURL:         strings.TrimRight(get("AES_BASE_URL", "http://localhost:8080"), "/"),
		DatabaseURL:     get("DATABASE_URL", db.DefaultURL),
		SessionSecret:   get("SESSION_SECRET", ""),
		SMSIssuer:       strings.TrimRight(get("SMS_ISSUER", "http://localhost:5445/api/v1/oidc"), "/"),
		ClientID:        get("SMS_CLIENT_ID", ""),
		ClientSecret:    get("SMS_CLIENT_SECRET", ""),
		WebhookSecret:   get("SMS_WEBHOOK_SECRET", ""),
		PortalURL:       strings.TrimRight(get("SMS_PORTAL_URL", "http://localhost:3000"), "/"),
		Timezone:        get("AES_TIMEZONE", "Africa/Lagos"),
		File:            file,
		Created:         created,
		FromEnvironment: fromEnv,
	}
	if cfg.DatabaseURL == db.DefaultURL && keepsLegacyDatabase(filepath.Dir(file)) {
		cfg.DatabaseURL = db.LegacyDefaultURL
	}
	cfg.DatabaseURL = besideSettings(cfg.DatabaseURL, filepath.Dir(file))
	if strings.EqualFold(cfg.HTTPSAddr, "off") {
		cfg.HTTPSAddr = ""
	}

	if cfg.SessionSecret == "" {
		return cfg, fmt.Errorf("missing setting: SESSION_SECRET (in %s)", file)
	}
	if len(cfg.SessionSecret) < 32 {
		return cfg, errors.New("SESSION_SECRET must be at least 32 characters")
	}
	// Penlumen School is optional: without it Exams runs on its own.
	if cfg.ClientID != "" && !strings.HasPrefix(cfg.SMSIssuer, "https://") && !strings.HasPrefix(cfg.SMSIssuer, "http://") {
		return cfg, fmt.Errorf("SMS_ISSUER must start with https:// (or http:// on the school network), e.g. https://api.yourschool.com/api/v1/oidc; it is %q", cfg.SMSIssuer)
	}
	if (cfg.ClientID == "") != (cfg.ClientSecret == "") {
		return cfg, errors.New("set both SMS_CLIENT_ID and SMS_CLIENT_SECRET to connect Penlumen School, or neither to run Exams on its own")
	}
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return cfg, fmt.Errorf("AES_TIMEZONE %q isn't a time zone, e.g. Africa/Lagos", cfg.Timezone)
	}
	cfg.Location = loc
	return cfg, nil
}

// keepsLegacyDatabase is true when DATABASE_URL isn't set and dir still has
// the SQLite file from before the rename (penlumen_ams.db) but no new one.
func keepsLegacyDatabase(dir string) bool {
	file := func(url string) string { return filepath.Join(dir, strings.TrimPrefix(url, "sqlite:")) }
	if _, err := os.Stat(file(db.DefaultURL)); err == nil {
		return false
	}
	_, err := os.Stat(file(db.LegacyDefaultURL))
	return err == nil
}

// Find is the settings file to use: .env in the working directory if there
// is one, otherwise .env next to the program (made there on first run). A
// program built by `go run` or `go test` lives in a temporary go-build
// folder, so it uses the working directory instead.
func Find() string {
	if _, err := os.Stat(FileName); err == nil {
		abs, _ := filepath.Abs(FileName)
		return abs
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if !strings.Contains(dir, "go-build") {
			return filepath.Join(dir, FileName)
		}
	}
	abs, _ := filepath.Abs(FileName)
	return abs
}

// besideSettings makes a relative SQLite path relative to the settings
// file's folder, so a double-clicked aes.exe keeps its database next to it
// whatever folder Windows starts it in.
func besideSettings(url, dir string) string {
	if strings.HasPrefix(url, "postgres://") || strings.HasPrefix(url, "postgresql://") {
		return url
	}
	path := strings.TrimPrefix(strings.TrimPrefix(url, "sqlite:"), "//")
	if path == "" || filepath.IsAbs(path) {
		return url
	}
	return "sqlite:" + filepath.Join(dir, path)
}

// readFile reads KEY=VALUE lines; nil (no error) when there's no file.
func readFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	values := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return values, scanner.Err()
}

// NewSecret is a random value for SESSION_SECRET.
func NewSecret() string {
	b := make([]byte, 36)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func create(path string) error {
	content := fmt.Sprintf(`# Settings for Exams (Penlumen AES). Change them from the app (Settings,
# or the setup page on first run) rather than here; restart Exams after
# editing this file by hand.

AES_ADDR=:8080
# https:// for students on other computers (camera and screen sharing need
# it). "off" turns it off.
AES_HTTPS_ADDR=:8443
AES_BASE_URL=http://localhost:8080
AES_TIMEZONE=Africa/Lagos

# Signs sign-in cookies. Keep it secret; changing it signs everyone out.
SESSION_SECRET=%s

# A SQLite file next to this one; or a postgres:// URL.
DATABASE_URL=sqlite:penlumen_aes.db

# Penlumen School (optional): filled in when you connect it on the setup page.
SMS_ISSUER=
SMS_CLIENT_ID=
SMS_CLIENT_SECRET=
SMS_WEBHOOK_SECRET=
SMS_PORTAL_URL=
`, NewSecret())
	return writeAtomic(path, content)
}

// Save sets keys in the settings file, keeping its other lines and
// comments, and adds keys it didn't have. An empty value clears a key. A
// line with a setting's old name (AMS_ADDR for AES_ADDR) is renamed.
func Save(path string, changes map[string]string) error {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(existing), "\r\n", "\n"), "\n")
	renamed := map[string]string{}
	for key := range changes {
		if old := Legacy(key); old != "" {
			renamed[old] = key
		}
	}
	done := map[string]bool{}
	kept := lines[:0]
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		key, _, ok := strings.Cut(trimmed, "=")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || !ok {
			kept = append(kept, line)
			continue
		}
		key = strings.TrimSpace(key)
		if current, ok := renamed[key]; ok {
			key = current
		}
		if value, change := changes[key]; change {
			if done[key] { // both the old and the new name were in the file
				continue
			}
			line = key + "=" + quote(value)
			done[key] = true
		}
		kept = append(kept, line)
	}
	lines = kept
	var added []string
	for key := range changes {
		if !done[key] {
			added = append(added, key)
		}
	}
	sort.Strings(added)
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for _, key := range added {
		lines = append(lines, key+"="+quote(changes[key]))
	}
	return writeAtomic(path, strings.Join(lines, "\n")+"\n")
}

// quote wraps values with spaces or # in quotes, so they read back the same.
func quote(v string) string {
	v = strings.ReplaceAll(strings.ReplaceAll(v, "\n", ""), "\r", "")
	if strings.ContainsAny(v, " #\"'") {
		return `"` + strings.ReplaceAll(v, `"`, "") + `"`
	}
	return v
}

// writeAtomic writes through a temporary file, so a crash never leaves a
// half-written settings file. It's only readable by the owner: it holds
// secrets.
func writeAtomic(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
