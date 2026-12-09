// Package config loads application configuration from a YAML file and VOD_* env vars.
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config is the runtime configuration. Env variables override file values.
type Config struct {
	HTTPAddr      string   `yaml:"http_addr"`
	DatabaseURL   string   `yaml:"database_url"`
	ThemeDir      string   `yaml:"theme_dir"`
	SiteName      string   `yaml:"site_name"`
	DefaultLocale string   `yaml:"default_locale"`
	Locales       []string `yaml:"locales"`
	LogLevel      string   `yaml:"log_level"`
}

// LoadBase loads configuration without requiring a database (theme tools, version).
func LoadBase(path string, getenv func(string) string) (Config, error) {
	cfg := Config{
		HTTPAddr:      ":8080",
		SiteName:      "VOD",
		DefaultLocale: "pl",
		Locales:       []string{"pl", "en"},
		LogLevel:      "info",
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("config: read %s: %w", path, err)
		}
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return Config{}, fmt.Errorf("config: parse %s: %w", path, err)
		}
	}
	set := func(dst *string, key string) {
		if v := getenv(key); v != "" {
			*dst = v
		}
	}
	set(&cfg.HTTPAddr, "VOD_HTTP_ADDR")
	set(&cfg.DatabaseURL, "VOD_DATABASE_URL")
	set(&cfg.ThemeDir, "VOD_THEME_DIR")
	set(&cfg.SiteName, "VOD_SITE_NAME")
	set(&cfg.DefaultLocale, "VOD_DEFAULT_LOCALE")
	set(&cfg.LogLevel, "VOD_LOG_LEVEL")
	if v := getenv("VOD_LOCALES"); v != "" {
		cfg.Locales = nil
		for _, l := range strings.Split(v, ",") {
			if l = strings.TrimSpace(l); l != "" {
				cfg.Locales = append(cfg.Locales, l)
			}
		}
	}
	return cfg, nil
}

// Load is LoadBase plus validation of settings required by serve/worker/migrate.
func Load(path string, getenv func(string) string) (Config, error) {
	cfg, err := LoadBase(path, getenv)
	if err != nil {
		return Config{}, err
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("config: database_url is required (set VOD_DATABASE_URL or database_url in the config file)")
	}
	return cfg, nil
}
