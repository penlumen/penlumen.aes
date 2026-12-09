package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The first run makes a settings file with a random session secret, and
// Load reads it back.
func TestLoadCreatesTheSettingsFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // a test binary lives in a temporary folder, so Find uses this
	for _, k := range Keys {
		t.Setenv(k, "")
		if old := Legacy(k); old != "" {
			t.Setenv(old, "")
		}
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Created || len(cfg.SessionSecret) < 32 || cfg.Connected() {
		t.Fatalf("created %v, secret %d characters, connected %v", cfg.Created, len(cfg.SessionSecret), cfg.Connected())
	}
	if want := "sqlite:" + filepath.Join(dir, "penlumen_aes.db"); cfg.DatabaseURL != want {
		t.Errorf("database %q, want %q", cfg.DatabaseURL, want)
	}
	again, err := Load()
	if err != nil || again.Created || again.SessionSecret != cfg.SessionSecret {
		t.Fatalf("second load: created %v, same secret %v, %v", again.Created, again.SessionSecret == cfg.SessionSecret, err)
	}

	// The environment wins over the file.
	t.Setenv("AES_TIMEZONE", "Europe/London")
	env, err := Load()
	if err != nil || env.Timezone != "Europe/London" || !env.FromEnvironment["AES_TIMEZONE"] {
		t.Fatalf("timezone %q from environment %v: %v", env.Timezone, env.FromEnvironment["AES_TIMEZONE"], err)
	}
}

// Settings from before the rename from AMS to AES still work: AMS_* in the
// environment or the file, and the old database file.
func TestLoadReadsSettingsFromBeforeTheRename(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, k := range Keys {
		t.Setenv(k, "")
		if old := Legacy(k); old != "" {
			t.Setenv(old, "")
		}
	}
	os.WriteFile(filepath.Join(dir, ".env"), []byte("AMS_ADDR=:9191\nAMS_TIMEZONE=Europe/Paris\nSESSION_SECRET="+strings.Repeat("s", 40)+"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "penlumen_ams.db"), nil, 0o600)
	t.Setenv("AMS_BASE_URL", "http://exams.test")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != ":9191" || cfg.Timezone != "Europe/Paris" || cfg.BaseURL != "http://exams.test" {
		t.Errorf("addr %q, timezone %q, base %q", cfg.Addr, cfg.Timezone, cfg.BaseURL)
	}
	if !cfg.FromEnvironment["AES_BASE_URL"] {
		t.Error("AMS_BASE_URL in the environment isn't shown as set by the environment")
	}
	if want := "sqlite:" + filepath.Join(dir, "penlumen_ams.db"); cfg.DatabaseURL != want {
		t.Errorf("database %q, want the old file %q", cfg.DatabaseURL, want)
	}

	// Once there's a database with the new name, that one is used.
	os.WriteFile(filepath.Join(dir, "penlumen_aes.db"), nil, 0o600)
	if cfg, _ = Load(); cfg.DatabaseURL != "sqlite:"+filepath.Join(dir, "penlumen_aes.db") {
		t.Errorf("database %q, want the new file", cfg.DatabaseURL)
	}
	t.Setenv("AES_UPDATED", "")
	t.Setenv("AMS_UPDATED", "1")
	if Getenv("AES_UPDATED") != "1" {
		t.Error("AMS_UPDATED from an older program isn't read")
	}
}

func TestSaveKeepsCommentsAndOtherLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(path, []byte("# about the port\r\nAES_ADDR=:8080\r\nSMS_CLIENT_ID=old\r\nOTHER=1\r\n"), 0o600)
	if err := Save(path, map[string]string{"AES_ADDR": ":9090", "SMS_CLIENT_ID": "", "SMS_PORTAL_URL": "https://my school"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	want := "# about the port\nAES_ADDR=:9090\nSMS_CLIENT_ID=\nOTHER=1\nSMS_PORTAL_URL=\"https://my school\"\n"
	if string(b) != want {
		t.Fatalf("got\n%s\nwant\n%s", b, want)
	}
	values, _ := readFile(path)
	if values["SMS_PORTAL_URL"] != "https://my school" {
		t.Errorf("read back %q", values["SMS_PORTAL_URL"])
	}
}

// Saving a setting renames its line from before the rename (AMS_ADDR), and
// drops the old line when the file has both names.
func TestSaveRenamesSettingsFromBeforeTheRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(path, []byte("AMS_ADDR=:8080\nAMS_TIMEZONE=Africa/Lagos\nAES_TIMEZONE=Africa/Lagos\nAMS_HTTPS_ADDR=off\n"), 0o600)
	if err := Save(path, map[string]string{"AES_ADDR": ":9090", "AES_TIMEZONE": "Europe/London"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	want := "AES_ADDR=:9090\nAES_TIMEZONE=Europe/London\nAMS_HTTPS_ADDR=off\n"
	if string(b) != want {
		t.Fatalf("got\n%s\nwant\n%s", b, want)
	}
}

func TestDatabaseBesideSettings(t *testing.T) {
	dir := filepath.Join("C:", "Exams")
	for in, want := range map[string]string{
		"sqlite:penlumen_aes.db":         "sqlite:" + filepath.Join(dir, "penlumen_aes.db"),
		"postgres://u:p@db/penlumen_aes": "postgres://u:p@db/penlumen_aes",
	} {
		if got := besideSettings(in, dir); got != want {
			t.Errorf("besideSettings(%q) = %q, want %q", in, got, want)
		}
	}
	abs, _ := filepath.Abs("x.db")
	if got := besideSettings("sqlite:"+abs, dir); !strings.HasSuffix(got, abs) {
		t.Errorf("an absolute path moved: %q", got)
	}
}
