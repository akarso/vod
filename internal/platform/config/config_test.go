package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestLoad_UnknownYAMLKeyIsError(t *testing.T) {
	p := writeFile(t, "databse_url: postgres://x\n")
	_, err := config.LoadBase(p, env(nil))
	if err == nil || !strings.Contains(err.Error(), "databse_url") {
		t.Fatalf("err = %v, want error naming databse_url", err)
	}
}

func TestLoad_RemovedLocalesKeyIsError(t *testing.T) {
	p := writeFile(t, "locales: [pl, en]\ndatabase_url: x\n")
	if _, err := config.Load(p, env(nil)); err == nil || !strings.Contains(err.Error(), "locales") {
		t.Fatalf("file: err = %v", err)
	}
	_, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "x", "VOD_LOCALES": "pl,en"}))
	if err == nil || !strings.Contains(err.Error(), "VOD_LOCALES") {
		t.Fatalf("env: err = %v", err)
	}
}

func TestLoad_InvalidLogLevelIsError(t *testing.T) {
	_, err := config.LoadBase("", env(map[string]string{"VOD_LOG_LEVEL": "chatty"}))
	if err == nil || !strings.Contains(err.Error(), "log_level") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoad_ShutdownTimeout(t *testing.T) {
	cfg, _ := config.LoadBase("", env(nil))
	if cfg.ShutdownTimeout != 30*time.Second {
		t.Fatalf("default = %v", cfg.ShutdownTimeout)
	}
	cfg, err := config.LoadBase("", env(map[string]string{"VOD_SHUTDOWN_TIMEOUT": "45s"}))
	if err != nil || cfg.ShutdownTimeout != 45*time.Second {
		t.Fatalf("cfg=%v err=%v", cfg.ShutdownTimeout, err)
	}
	if _, err := config.LoadBase("", env(map[string]string{"VOD_SHUTDOWN_TIMEOUT": "soon"})); err == nil {
		t.Fatal("want error for bad duration")
	}
}

func TestLoad_ShutdownTimeoutRange(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		env  map[string]string
	}{
		"zero":                               {env: map[string]string{"VOD_SHUTDOWN_TIMEOUT": "0s"}},
		"negative":                           {env: map[string]string{"VOD_SHUTDOWN_TIMEOUT": "-5s"}},
		"below one second":                   {env: map[string]string{"VOD_SHUTDOWN_TIMEOUT": "500ms"}},
		"above ten minutes (typo like 300m)": {env: map[string]string{"VOD_SHUTDOWN_TIMEOUT": "300m"}},
		"bare yaml integer (would be 30ns)":  {file: "shutdown_timeout: 30\n"},
	} {
		p := ""
		if tc.file != "" {
			p = writeFile(t, tc.file)
		}
		_, err := config.LoadBase(p, env(tc.env))
		if err == nil {
			t.Errorf("%s: accepted, want error", name)
		} else if tc.file == "" && !strings.Contains(err.Error(), "shutdown_timeout") {
			t.Errorf("%s: err = %v, want shutdown_timeout error", name, err) // YAML's own error for a bare int names no key
		}
	}
}

func TestLoad_LiveAssetsFlag(t *testing.T) {
	cfg, _ := config.LoadBase("", env(nil))
	if cfg.LiveAssets {
		t.Fatal("LiveAssets must default to off")
	}
	cfg, err := config.LoadBase("", env(map[string]string{"VOD_LIVE_ASSETS": "1"}))
	if err != nil || !cfg.LiveAssets {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	if _, err := config.LoadBase("", env(map[string]string{"VOD_LIVE_ASSETS": "maybe"})); err == nil {
		t.Fatal("want error for non-boolean")
	}
}

func TestLoad_LiveAssetsEmptyZeroFalseMeanOff(t *testing.T) {
	for _, v := range []string{"", "0", "false"} {
		cfg, err := config.LoadBase("", env(map[string]string{"VOD_LIVE_ASSETS": v}))
		if err != nil || cfg.LiveAssets {
			t.Errorf("VOD_LIVE_ASSETS=%q: LiveAssets=%v err=%v, want off", v, cfg.LiveAssets, err)
		}
	}
}

func TestLoad_MediaDirAndBaseURL(t *testing.T) {
	cfg, err := config.LoadBase("", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BaseURL != "http://localhost:8080" || cfg.MediaDir != "" {
		t.Fatalf("defaults: BaseURL=%q MediaDir=%q", cfg.BaseURL, cfg.MediaDir)
	}
	cfg, err = config.LoadBase("", env(map[string]string{"VOD_MEDIA_DIR": "/srv/media", "VOD_BASE_URL": "https://vod.example.pl"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MediaDir != "/srv/media" || cfg.BaseURL != "https://vod.example.pl" {
		t.Fatalf("env: BaseURL=%q MediaDir=%q", cfg.BaseURL, cfg.MediaDir)
	}
}

func TestLoad_InvalidBaseURL(t *testing.T) {
	for _, v := range []string{"vod.example.pl", "ftp://x", "https://x/", "https://x/path", "https://", "https://u:p@x"} {
		if _, err := config.LoadBase("", env(map[string]string{"VOD_BASE_URL": v})); err == nil || !strings.Contains(err.Error(), "base_url") {
			t.Errorf("base_url %q: err = %v, want base_url error", v, err)
		}
	}
}

func TestLoad_IdentityDefaults(t *testing.T) {
	cfg, err := config.LoadBase("", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ViewerAccounts || cfg.SMTPAddr != "" || cfg.SMTPTLS != "starttls" || cfg.SMTPFrom != "" {
		t.Fatalf("defaults: %+v", cfg)
	}
}

func TestLoad_IdentityEnv(t *testing.T) {
	cfg, err := config.LoadBase("", env(map[string]string{
		"VOD_VIEWER_ACCOUNTS": "true", "VOD_SMTP_ADDR": "mailpit:1025", "VOD_SMTP_USER": "u", "VOD_SMTP_PASSWORD": "p",
		"VOD_SMTP_FROM": "VOD <no-reply@example.pl>", "VOD_SMTP_TLS": "starttls",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ViewerAccounts || cfg.SMTPAddr != "mailpit:1025" || cfg.SMTPUser != "u" || cfg.SMTPPassword != "p" || cfg.SMTPTLS != "starttls" || cfg.SMTPFrom != "VOD <no-reply@example.pl>" {
		t.Fatalf("env: %+v", cfg)
	}
}

func TestLoad_IdentityValidation(t *testing.T) {
	cases := map[string]map[string]string{
		"VOD_VIEWER_ACCOUNTS": {"VOD_VIEWER_ACCOUNTS": "maybe"},
		"smtp_tls":            {"VOD_SMTP_TLS": "ssl"},
		"smtp_from":           {"VOD_SMTP_ADDR": "h:25", "VOD_SMTP_FROM": ""},
		"smtp_addr":           {"VOD_SMTP_ADDR": "no-port", "VOD_SMTP_FROM": "a@b.pl"},
		"smtp_user":           {"VOD_SMTP_ADDR": "h:25", "VOD_SMTP_FROM": "a@b.pl", "VOD_SMTP_TLS": "none", "VOD_SMTP_USER": "u"},
	}
	for want, m := range cases {
		if _, err := config.LoadBase("", env(m)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want containing %q", m, err, want)
		}
	}
}

func TestLoad_TrustedProxies(t *testing.T) {
	cfg, err := config.LoadBase("", func(k string) string {
		return map[string]string{"VOD_TRUSTED_PROXIES": "10.1.0.0/16, 2001:db8::/32"}[k]
	})
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0].String() != "10.1.0.0/16" {
		t.Fatalf("%+v %v", cfg.TrustedProxies, err)
	}
	if def, _ := config.LoadBase("", func(string) string { return "" }); len(def.TrustedProxies) != len(config.DefaultTrustedProxies) {
		t.Fatalf("default = %v", def.TrustedProxies)
	}
	bare, err := config.LoadBase("", func(k string) string { return map[string]string{"VOD_TRUSTED_PROXIES": "10.0.0.1"}[k] })
	if err != nil || len(bare.TrustedProxies) != 1 || bare.TrustedProxies[0].String() != "10.0.0.1/32" {
		t.Fatalf("bare address: %v %v", bare.TrustedProxies, err)
	}
	for _, v := range []string{"none", "None", "NONE"} {
		none, err := config.LoadBase("", func(k string) string { return map[string]string{"VOD_TRUSTED_PROXIES": v}[k] })
		if err != nil || len(none.TrustedProxies) != 0 {
			t.Fatalf("%s must trust nobody: %v %v", v, none.TrustedProxies, err)
		}
	}
	if _, err := config.LoadBase("", func(k string) string { return map[string]string{"VOD_TRUSTED_PROXIES": "not-an-address"}[k] }); err == nil {
		t.Fatal("garbage must be rejected")
	}
}

func TestConfig_IsHTTPS(t *testing.T) {
	for base, want := range map[string]bool{"https://a.pl": true, "HTTPS://a.pl": true, "http://a.pl": false} {
		if got := (config.Config{BaseURL: base}).IsHTTPS(); got != want {
			t.Errorf("%s = %v", base, got)
		}
	}
}

func TestLoad_UploadSettings(t *testing.T) {
	base := map[string]string{"VOD_DATABASE_URL": "postgres://x"}
	cfg, err := config.Load("", env(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StorageDir != "" || cfg.UploadMaxGB != 200 || cfg.UploadReserveGB != 20 || cfg.UploadChunkMB != 32 {
		t.Fatalf("defaults = %q %d %d %d", cfg.StorageDir, cfg.UploadMaxGB, cfg.UploadReserveGB, cfg.UploadChunkMB)
	}
	p := writeFile(t, "database_url: postgres://x\nstorage_dir: /srv/s\nupload_max_gb: 50\nupload_reserve_gb: 0\nupload_chunk_mb: 8\n")
	cfg, err = config.Load(p, env(nil))
	if err != nil || cfg.StorageDir != "/srv/s" || cfg.UploadMaxGB != 50 || cfg.UploadReserveGB != 0 || cfg.UploadChunkMB != 8 {
		t.Fatalf("file = %+v, %v", cfg, err)
	}
	e := map[string]string{"VOD_DATABASE_URL": "postgres://x", "VOD_STORAGE_DIR": "/st", "VOD_UPLOAD_MAX_GB": "300",
		"VOD_UPLOAD_RESERVE_GB": "5", "VOD_UPLOAD_CHUNK_MB": "1"}
	cfg, err = config.Load(p, env(e))
	if err != nil || cfg.StorageDir != "/st" || cfg.UploadMaxGB != 300 || cfg.UploadReserveGB != 5 || cfg.UploadChunkMB != 1 {
		t.Fatalf("env = %+v, %v", cfg, err)
	}
	for k, v := range map[string]string{
		"VOD_UPLOAD_MAX_GB": "0", "VOD_UPLOAD_RESERVE_GB": "-1", "VOD_UPLOAD_CHUNK_MB": "33",
	} {
		bad := map[string]string{"VOD_DATABASE_URL": "postgres://x", k: v}
		if _, err := config.Load("", env(bad)); err == nil || !strings.Contains(err.Error(), strings.ToLower(strings.TrimPrefix(k, "VOD_"))) {
			t.Errorf("%s=%s: err = %v", k, v, err)
		}
	}
	for k, v := range map[string]string{"VOD_UPLOAD_MAX_GB": "10001", "VOD_UPLOAD_CHUNK_MB": "abc"} {
		if _, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "postgres://x", k: v})); err == nil {
			t.Errorf("%s=%s accepted", k, v)
		}
	}
}

func TestLoad_EncoderDefaults(t *testing.T) {
	cfg, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "postgres://x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EncodePreset != "medium" || cfg.EncoderConcurrency != 1 || cfg.EncoderFFmpeg != "ffmpeg" || cfg.EncoderFFprobe != "ffprobe" {
		t.Fatalf("defaults = %q %d %q %q", cfg.EncodePreset, cfg.EncoderConcurrency, cfg.EncoderFFmpeg, cfg.EncoderFFprobe)
	}
	p := writeFile(t, "database_url: postgres://x\nencode_preset: slow\nencoder_concurrency: 2\nencoder_ffmpeg: /opt/ff/ffmpeg\nencoder_ffprobe: /opt/ff/ffprobe\n")
	cfg, err = config.Load(p, env(nil))
	if err != nil || cfg.EncodePreset != "slow" || cfg.EncoderConcurrency != 2 || cfg.EncoderFFmpeg != "/opt/ff/ffmpeg" || cfg.EncoderFFprobe != "/opt/ff/ffprobe" {
		t.Fatalf("file = %+v, %v", cfg, err)
	}
	cfg, err = config.Load(p, env(map[string]string{"VOD_ENCODE_PRESET": "veryfast", "VOD_ENCODER_CONCURRENCY": "3",
		"VOD_ENCODER_FFMPEG": "ff", "VOD_ENCODER_FFPROBE": "fp"}))
	if err != nil || cfg.EncodePreset != "veryfast" || cfg.EncoderConcurrency != 3 || cfg.EncoderFFmpeg != "ff" || cfg.EncoderFFprobe != "fp" {
		t.Fatalf("env = %+v, %v", cfg, err)
	}
}

func TestLoad_EncodePresetInvalid(t *testing.T) {
	for k, v := range map[string]string{"VOD_ENCODE_PRESET": "ultrafast", "VOD_ENCODER_CONCURRENCY": "0"} {
		_, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "postgres://x", k: v}))
		if err == nil || !strings.Contains(err.Error(), strings.ToLower(strings.TrimPrefix(k, "VOD_"))) {
			t.Errorf("%s=%s: err = %v", k, v, err)
		}
	}
}

func TestLoad_EncoderPackager(t *testing.T) {
	cfg, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "postgres://x"}))
	if err != nil || cfg.EncoderPackager != "packager" {
		t.Fatalf("default = %q, %v", cfg.EncoderPackager, err)
	}
	p := writeFile(t, "database_url: postgres://x\nencoder_packager: /opt/shaka/packager\n")
	if cfg, err = config.Load(p, env(nil)); err != nil || cfg.EncoderPackager != "/opt/shaka/packager" {
		t.Fatalf("file = %q, %v", cfg.EncoderPackager, err)
	}
	if cfg, err = config.Load(p, env(map[string]string{"VOD_ENCODER_PACKAGER": "pk"})); err != nil || cfg.EncoderPackager != "pk" {
		t.Fatalf("env = %q, %v", cfg.EncoderPackager, err)
	}
}

func TestLoad_StreamSettings(t *testing.T) {
	base := map[string]string{"VOD_DATABASE_URL": "postgres://x"}
	with := func(k, v string) map[string]string {
		m := map[string]string{k: v}
		for a, b := range base {
			m[a] = b
		}
		return m
	}
	cfg, err := config.Load("", env(base))
	if err != nil || cfg.StreamTTL != 10*time.Minute || cfg.StreamSecret != "" || cfg.NginxURL != "" {
		t.Fatalf("defaults: %+v, %v", cfg, err)
	}
	good := strings.Repeat("A", 40) + "_-9"
	if cfg, err := config.Load("", env(with("VOD_STREAM_SECRET", good))); err != nil || cfg.StreamSecret != good {
		t.Fatalf("good secret: %v", err)
	}
	for _, bad := range []string{strings.Repeat("A", 42), strings.Repeat("A", 42) + "\"", strings.Repeat("A", 42) + "$", strings.Repeat("A", 42) + " ", strings.Repeat("A", 42) + "+"} {
		if _, err := config.Load("", env(with("VOD_STREAM_SECRET", bad))); err == nil || !strings.Contains(err.Error(), "stream_secret") {
			t.Errorf("secret %q: err = %v", bad, err)
		}
	}
	for _, bad := range []string{"4s", "2h", "x"} {
		if _, err := config.Load("", env(with("VOD_STREAM_TTL", bad))); err == nil {
			t.Errorf("ttl %q: no error", bad)
		}
	}
	if cfg, err := config.Load("", env(with("VOD_STREAM_TTL", "6s"))); err != nil || cfg.StreamTTL != 6*time.Second {
		t.Fatalf("ttl 6s: %v", err)
	}
	if cfg, err := config.Load("", env(base)); err != nil || cfg.StreamGrace != 6*time.Hour {
		t.Fatalf("default grace: %v, %v", cfg.StreamGrace, err)
	}
	if cfg, err := config.Load("", env(with("VOD_STREAM_GRACE", "10m"))); err != nil || cfg.StreamGrace != 10*time.Minute {
		t.Fatalf("grace 10m: %v", err)
	}
	// No session renews past 12 h (playback's SessionMaxAge): a longer
	// grace would only hold disk.
	if cfg, err := config.Load("", env(with("VOD_STREAM_GRACE", "12h"))); err != nil || cfg.StreamGrace != 12*time.Hour {
		t.Fatalf("grace 12h: %v", err)
	}
	for _, bad := range []string{"9m", "12h1m", "169h", "x"} {
		if _, err := config.Load("", env(with("VOD_STREAM_GRACE", bad))); err == nil {
			t.Errorf("grace %q: no error", bad)
		}
	}
	if _, err := config.Load("", env(map[string]string{"VOD_DATABASE_URL": "postgres://x", "VOD_STREAM_GRACE": "20m", "VOD_STREAM_TTL": "30m"})); err == nil ||
		!strings.Contains(err.Error(), "stream_grace") || !strings.Contains(err.Error(), "stream_ttl") {
		t.Errorf("grace shorter than ttl: %v", err)
	}
	if cfg, err := config.Load("", env(with("VOD_NGINX_URL", "http://nginx"))); err != nil || cfg.NginxURL != "http://nginx" {
		t.Fatalf("nginx url: %v", err)
	}
	if _, err := config.Load("", env(with("VOD_NGINX_URL", "ftp://x"))); err == nil || !strings.Contains(err.Error(), "nginx_url") {
		t.Errorf("ftp nginx url: %v", err)
	}
}
