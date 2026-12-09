package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/config"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "vod.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoad_EnvOverridesFile(t *testing.T) {
	p := writeFile(t, "http_addr: \":8080\"\ndatabase_url: postgres://file\n")
	cfg, err := config.Load(p, env(map[string]string{"VOD_HTTP_ADDR": ":9000"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":9000" {
		t.Fatalf("HTTPAddr = %q, want :9000", cfg.HTTPAddr)
	}
	if cfg.DatabaseURL != "postgres://file" {
		t.Fatalf("DatabaseURL = %q, want value from file", cfg.DatabaseURL)
	}
}

func TestLoad_MissingDatabaseURL(t *testing.T) {
	_, err := config.Load("", env(nil))
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("err = %v, want mention of DATABASE_URL", err)
	}
}

func TestLoad_Defaults(t *testing.T) {
	cfg, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "postgres://x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultLocale != "pl" || cfg.HTTPAddr != ":8080" || cfg.LogLevel != "info" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.Locales, []string{"pl", "en"}) {
		t.Fatalf("Locales = %v", cfg.Locales)
	}
}

func TestLoad_BadYAMLNamesFile(t *testing.T) {
	p := writeFile(t, "http_addr: [unclosed")
	_, err := config.Load(p, env(map[string]string{"VOD_DATABASE_URL": "x"}))
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("err = %v, want mention of %s", err, p)
	}
}

func TestLoadBase_DoesNotRequireDatabase(t *testing.T) {
	if _, err := config.LoadBase("", env(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestLoad_LocalesFromEnv(t *testing.T) {
	cfg, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "x", "VOD_LOCALES": "pl, en,de"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Locales, []string{"pl", "en", "de"}) {
		t.Fatalf("Locales = %v", cfg.Locales)
	}
}

func TestLoad_SiteNameDefaultAndEnv(t *testing.T) {
	cfg, _ := config.LoadBase("", env(nil))
	if cfg.SiteName != "VOD" {
		t.Fatalf("default SiteName = %q", cfg.SiteName)
	}
	cfg, _ = config.LoadBase("", env(map[string]string{"VOD_SITE_NAME": "Teatr"}))
	if cfg.SiteName != "Teatr" {
		t.Fatalf("SiteName = %q", cfg.SiteName)
	}
}
