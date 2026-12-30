// Package config loads application configuration from a YAML file and VOD_* env vars.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Config is the runtime configuration. Env variables override file values.
type Config struct {
	HTTPAddr        string        `yaml:"http_addr"`
	DatabaseURL     string        `yaml:"database_url"`
	ThemeDir        string        `yaml:"theme_dir"`
	MediaDir        string        `yaml:"media_dir"` // catalog images, served under /media/
	BaseURL         string        `yaml:"base_url"`  // public origin for canonical/OG/sitemap URLs
	SiteName        string        `yaml:"site_name"`
	DefaultLocale   string        `yaml:"default_locale"`
	LogLevel        string        `yaml:"log_level"`
	LiveAssets      bool          `yaml:"live_assets"`      // re-hash static assets per request (dev)
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"` // worker drain time on SIGTERM

	ViewerAccounts bool   `yaml:"viewer_accounts"` // expose viewer login/account routes (off: guests only)
	SMTPAddr       string `yaml:"smtp_addr"`       // host:port; empty = log mails instead of sending (dev)
	SMTPUser       string `yaml:"smtp_user"`
	SMTPPassword   string `yaml:"smtp_password"`
	SMTPFrom       string `yaml:"smtp_from"` // required with smtp_addr
	SMTPTLS        string `yaml:"smtp_tls"`  // none | starttls | tls

	// Recordings uploaded in the admin panel. StorageDir empty = uploads off.
	StorageDir string `yaml:"storage_dir"` // uploads/ and originals/; never under media_dir
	// Stream links (ADR-004). StreamSecret is shared with nginx; serve
	// needs it when storage_dir is set. Prefer VOD_STREAM_SECRET.
	StreamSecret    string        `yaml:"stream_secret"`
	StreamTTL       time.Duration `yaml:"stream_ttl"`        // how long a signed link works (5s to 1h)
	StreamGrace     time.Duration `yaml:"stream_grace"`      // a replaced stream plays on this long (10m to 12h, at least stream_ttl)
	NginxURL        string        `yaml:"nginx_url"`         // nginx as vod doctor reaches it; empty = base_url
	UploadMaxGB     int           `yaml:"upload_max_gb"`     // largest accepted recording
	UploadReserveGB int           `yaml:"upload_reserve_gb"` // free space an upload must leave in storage_dir
	UploadChunkMB   int           `yaml:"upload_chunk_mb"`   // browser chunk size; nginx allows 40m per request

	// The encoder process (vod encoder).
	EncodePreset       string `yaml:"encode_preset"`       // x264 preset: veryfast, faster, fast, medium, slow
	EncoderConcurrency int    `yaml:"encoder_concurrency"` // jobs at once per encoder process
	EncoderFFmpeg      string `yaml:"encoder_ffmpeg"`      // program name or path
	EncoderFFprobe     string `yaml:"encoder_ffprobe"`
	EncoderPackager    string `yaml:"encoder_packager"`

	// TrustedProxies are the peers whose X-Real-IP is believed (the reverse proxy in front).
	TrustedProxies []netip.Prefix `yaml:"trusted_proxies"`
}

// DefaultTrustedProxies: loopback and private ranges (nginx on the host or in a compose network).
var DefaultTrustedProxies = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7"),
}

// IsHTTPS reports whether base_url is an https origin (the scheme is case-insensitive).

// MaxStreamTTL is the longest stream_ttl accepted. The media sweep's
// RestartHold must outlast it (a test in cmd/vod checks).
const MaxStreamTTL = time.Hour

func (c Config) IsHTTPS() bool {
	u, err := url.Parse(c.BaseURL)
	return err == nil && strings.EqualFold(u.Scheme, "https")
}

// streamSecretRe: base64url only (other characters break nginx quoting),
// 32 random bytes at least. Same rule as securelink.ValidSecret.
var streamSecretRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43,}$`)

// originOK: http(s)://host[:port], no path, user or query.
func originOK(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Path == "" && u.User == nil && u.RawQuery == ""
}

// LoadBase loads configuration without requiring a database (theme tools, version).
func LoadBase(path string, getenv func(string) string) (Config, error) {
	cfg := Config{
		HTTPAddr:        ":8080",
		BaseURL:         "http://localhost:8080",
		SiteName:        "VOD",
		DefaultLocale:   "pl",
		LogLevel:        "info",
		SMTPTLS:         "starttls",
		ShutdownTimeout: 30 * time.Second,
		TrustedProxies:  DefaultTrustedProxies,
		UploadMaxGB:     200,
		UploadReserveGB: 20,
		UploadChunkMB:   32,
		StreamTTL:       10 * time.Minute,
		StreamGrace:     6 * time.Hour,

		EncodePreset:       "medium",
		EncoderConcurrency: 1,
		EncoderFFmpeg:      "ffmpeg",
		EncoderFFprobe:     "ffprobe",
		EncoderPackager:    "packager",
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("config: read %s: %w", path, err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true) // a typo or a removed key must not be ignored silently
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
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
	set(&cfg.MediaDir, "VOD_MEDIA_DIR")
	set(&cfg.BaseURL, "VOD_BASE_URL")
	set(&cfg.SiteName, "VOD_SITE_NAME")
	set(&cfg.DefaultLocale, "VOD_DEFAULT_LOCALE")
	set(&cfg.LogLevel, "VOD_LOG_LEVEL")
	set(&cfg.SMTPAddr, "VOD_SMTP_ADDR")
	set(&cfg.SMTPUser, "VOD_SMTP_USER")
	set(&cfg.SMTPPassword, "VOD_SMTP_PASSWORD")
	set(&cfg.SMTPFrom, "VOD_SMTP_FROM")
	set(&cfg.SMTPTLS, "VOD_SMTP_TLS")
	set(&cfg.StorageDir, "VOD_STORAGE_DIR")
	set(&cfg.StreamSecret, "VOD_STREAM_SECRET")
	set(&cfg.NginxURL, "VOD_NGINX_URL")
	set(&cfg.EncodePreset, "VOD_ENCODE_PRESET")
	set(&cfg.EncoderFFmpeg, "VOD_ENCODER_FFMPEG")
	set(&cfg.EncoderFFprobe, "VOD_ENCODER_FFPROBE")
	set(&cfg.EncoderPackager, "VOD_ENCODER_PACKAGER")
	for _, n := range []struct {
		dst      *int
		key      string
		min, max int
	}{
		{&cfg.UploadMaxGB, "upload_max_gb", 1, 10000},
		{&cfg.UploadReserveGB, "upload_reserve_gb", 0, 10000},
		{&cfg.UploadChunkMB, "upload_chunk_mb", 1, 32},
		{&cfg.EncoderConcurrency, "encoder_concurrency", 1, 16},
	} {
		env := "VOD_" + strings.ToUpper(n.key)
		if v := getenv(env); v != "" {
			i, err := strconv.Atoi(v)
			if err != nil {
				return Config{}, fmt.Errorf("config: %s: %w", env, err)
			}
			*n.dst = i
		}
		if *n.dst < n.min || *n.dst > n.max {
			return Config{}, fmt.Errorf("config: %s %d is out of range (%d to %d)", n.key, *n.dst, n.min, n.max)
		}
	}
	switch cfg.EncodePreset {
	case "veryfast", "faster", "fast", "medium", "slow":
	default:
		return Config{}, fmt.Errorf("config: encode_preset %q is not one of veryfast, faster, fast, medium, slow", cfg.EncodePreset)
	}
	if v := strings.TrimSpace(getenv("VOD_TRUSTED_PROXIES")); v != "" {
		cfg.TrustedProxies = nil
		if !strings.EqualFold(v, "none") { // "none": trust no peer, X-Real-IP is ignored
			for _, part := range strings.Split(v, ",") {
				part = strings.TrimSpace(part)
				p, err := netip.ParsePrefix(part)
				if err != nil { // a bare address means a single host
					a, aerr := netip.ParseAddr(part)
					if aerr != nil {
						return Config{}, fmt.Errorf("config: VOD_TRUSTED_PROXIES: %q is neither a CIDR nor an address (use a comma-separated list, or none)", part)
					}
					p = netip.PrefixFrom(a, a.BitLen())
				}
				cfg.TrustedProxies = append(cfg.TrustedProxies, p)
			}
		}
	}
	if v := getenv("VOD_VIEWER_ACCOUNTS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: VOD_VIEWER_ACCOUNTS: %w", err)
		}
		cfg.ViewerAccounts = b
	}
	if getenv("VOD_LOCALES") != "" {
		return Config{}, errors.New("config: VOD_LOCALES is no longer supported; the locale list lives in the theme's theme.yaml, the default in VOD_DEFAULT_LOCALE")
	}
	if v := getenv("VOD_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: VOD_SHUTDOWN_TIMEOUT: %w", err)
		}
		cfg.ShutdownTimeout = d
	}
	if v := getenv("VOD_STREAM_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: VOD_STREAM_TTL: %w", err)
		}
		cfg.StreamTTL = d
	}
	if cfg.StreamTTL < 5*time.Second || cfg.StreamTTL > MaxStreamTTL {
		return Config{}, fmt.Errorf("config: stream_ttl %v is out of range (5s to 1h)", cfg.StreamTTL)
	}
	if v := getenv("VOD_STREAM_GRACE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: VOD_STREAM_GRACE: %w", err)
		}
		cfg.StreamGrace = d
	}
	// 12 h is the longest a playback session renews: more would only hold disk.
	if cfg.StreamGrace < 10*time.Minute || cfg.StreamGrace > 12*time.Hour {
		return Config{}, fmt.Errorf("config: stream_grace %v is out of range (10m to 12h)", cfg.StreamGrace)
	}
	if cfg.StreamGrace < cfg.StreamTTL {
		return Config{}, fmt.Errorf("config: stream_grace %v is shorter than stream_ttl %v", cfg.StreamGrace, cfg.StreamTTL)
	}
	if cfg.StreamSecret != "" && !streamSecretRe.MatchString(cfg.StreamSecret) {
		return Config{}, errors.New("config: stream_secret must be at least 43 characters of A-Z, a-z, 0-9, _ and - (e.g. openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')")
	}
	if cfg.NginxURL != "" && !originOK(cfg.NginxURL) {
		return Config{}, fmt.Errorf("config: invalid nginx_url %q (want http(s)://host[:port] without a path or trailing slash)", cfg.NginxURL)
	}
	if v := getenv("VOD_LIVE_ASSETS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("config: VOD_LIVE_ASSETS: %w", err)
		}
		cfg.LiveAssets = b
	}
	if !originOK(cfg.BaseURL) {
		return Config{}, fmt.Errorf("config: invalid base_url %q (want http(s)://host[:port] without a path or trailing slash)", cfg.BaseURL)
	}
	if cfg.ShutdownTimeout > 10*time.Minute {
		return Config{}, fmt.Errorf("config: shutdown_timeout %v is too large (maximum 10m)", cfg.ShutdownTimeout)
	}
	if cfg.ShutdownTimeout < time.Second {
		return Config{}, fmt.Errorf("config: shutdown_timeout %v is too small (minimum 1s; use a unit, e.g. 30s — a bare number in YAML means nanoseconds)", cfg.ShutdownTimeout)
	}
	if cfg.SMTPTLS != "none" && cfg.SMTPTLS != "starttls" && cfg.SMTPTLS != "tls" {
		return Config{}, fmt.Errorf("config: invalid smtp_tls %q (want none, starttls or tls)", cfg.SMTPTLS)
	}
	if cfg.SMTPAddr != "" {
		if _, _, err := net.SplitHostPort(cfg.SMTPAddr); err != nil {
			return Config{}, fmt.Errorf("config: invalid smtp_addr %q (want host:port)", cfg.SMTPAddr)
		}
		if cfg.SMTPUser != "" && cfg.SMTPTLS == "none" {
			return Config{}, errors.New("config: smtp_user needs smtp_tls starttls or tls (credentials must not cross the network in clear text)")
		}
		if cfg.SMTPFrom == "" {
			return Config{}, errors.New("config: smtp_from is required when smtp_addr is set")
		}
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(strings.ToLower(cfg.LogLevel))); err != nil {
		return Config{}, fmt.Errorf("config: invalid log_level %q (want debug, info, warn or error, optionally with an offset like info+2)", cfg.LogLevel)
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
