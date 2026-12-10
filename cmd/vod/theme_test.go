package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func themeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runCmd(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, &out, &errOut, envOf(env))
	return code, out.String(), errOut.String()
}

func TestRun_ThemeCheckPassesForDefault(t *testing.T) {
	if code, _, errOut := runCmd(t, nil, "theme:check"); code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestRun_ThemeCheckFailsForBrokenTemplate(t *testing.T) {
	dir := themeDir(t, map[string]string{"pages/home.html": `{{ define "content" }}{{ .Nope }}{{ end }}`})
	code, _, errOut := runCmd(t, map[string]string{"VOD_THEME_DIR": dir}, "theme:check")
	if code != 1 || !strings.Contains(errOut, "pages/home.html") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestRun_ThemeCheckFailsOnContractMismatch(t *testing.T) {
	dir := themeDir(t, map[string]string{"theme.yaml": "name: x\nversion: 1.0.0\ncontract: 2\nlocales: [pl, en]\n"})
	code, _, errOut := runCmd(t, map[string]string{"VOD_THEME_DIR": dir}, "theme:check")
	if code != 1 || !strings.Contains(errOut, "contract") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestRun_ThemeFixturesPrintsJSON(t *testing.T) {
	code, out, errOut := runCmd(t, nil, "theme:fixtures")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	var v map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil || v["home"]["pl"] == nil || v["home"]["en"] == nil {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestRun_ServeRefusesIncompatibleTheme(t *testing.T) {
	dir := themeDir(t, map[string]string{"theme.yaml": "name: x\nversion: 1.0.0\ncontract: 2\nlocales: [pl]\n"})
	code, _, errOut := runCmd(t, map[string]string{"VOD_DATABASE_URL": "postgres://x@127.0.0.1:1/none", "VOD_THEME_DIR": dir}, "serve")
	if code != 1 || !strings.Contains(errOut, "contract") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func httpGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRun_ServeRendersHomeAndPicksUpThemeFileChanges(t *testing.T) {
	pool := testdb.New(t)
	dir := themeDir(t, map[string]string{"static/css/theme.css": "/* v1 */"})
	env := map[string]string{
		"VOD_DATABASE_URL": pool.Config().ConnString(),
		"VOD_HTTP_ADDR":    "127.0.0.1:18090",
		"VOD_THEME_DIR":    dir,
		"VOD_SITE_NAME":    "Teatr",
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve"}, &bytes.Buffer{}, &bytes.Buffer{}, envOf(env)) }()
	defer func() { cancel(); <-done }()

	base := "http://127.0.0.1:18090"
	for i := 0; i < 50; i++ {
		if resp, err := http.Get(base + "/healthz"); err == nil {
			resp.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code, body := httpGet(t, base+"/"); code != 200 || !strings.Contains(body, "Teatr") || !strings.Contains(body, `lang="pl"`) {
		t.Fatalf("home: code=%d body=%s", code, body)
	}
	if code, body := httpGet(t, base+"/en/"); code != 200 || !strings.Contains(body, `lang="en"`) {
		t.Fatalf("en: code=%d", code)
	}
	if _, body := httpGet(t, base+"/static/css/theme.css"); !strings.Contains(body, "v1") {
		t.Fatalf("css = %q", body)
	}
	if err := os.WriteFile(filepath.Join(dir, "static/css/theme.css"), []byte("/* v2 */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, body := httpGet(t, base+"/static/css/theme.css"); !strings.Contains(body, "v2") {
		t.Fatalf("css after change = %q, want v2 without restart", body)
	}
}

func TestRun_DoctorReportsIncompatibleTheme(t *testing.T) {
	dir := themeDir(t, map[string]string{"theme.yaml": "name: x\nversion: 1.0.0\ncontract: 2\nlocales: [pl]\n"})
	code, out, _ := runCmd(t, map[string]string{"VOD_DATABASE_URL": "postgres://x@127.0.0.1:1/none?connect_timeout=1", "VOD_THEME_DIR": dir}, "doctor")
	if code != 1 || !strings.Contains(out, "FAIL theme") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestThemeFS_SymlinkOutsideThemeDirIsNotReadable(t *testing.T) {
	secretDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(secretDir, "secret.txt"), []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := themeDir(t, map[string]string{"static/css/ok.css": "ok"})
	if err := os.Symlink(filepath.Join(secretDir, "secret.txt"), filepath.Join(dir, "static/css/x.css")); err != nil {
		t.Fatal(err)
	}
	fsys, err := themeFS(config.Config{ThemeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := fs.ReadFile(fsys, "static/css/x.css"); err == nil {
		t.Fatalf("symlink escaped theme dir, read %q", b)
	}
	if _, err := fs.ReadFile(fsys, "static/css/ok.css"); err != nil {
		t.Fatalf("regular file must stay readable: %v", err)
	}
}

func TestThemeFS_SymlinkInsideThemeDirStillWorks(t *testing.T) {
	dir := themeDir(t, map[string]string{"static/shared/real.css": "real"})
	if err := os.Symlink("shared", filepath.Join(dir, "static/alias")); err != nil {
		t.Fatal(err)
	}
	fsys, err := themeFS(config.Config{ThemeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := fs.ReadFile(fsys, "static/alias/real.css"); err != nil || string(b) != "real" {
		t.Fatalf("b=%q err=%v", b, err)
	}
}

func TestThemeFS_SymlinkedDirectoryOutsideThemeDirIsNotReadable(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.css"), []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := themeDir(t, map[string]string{"static/ok.css": "ok"})
	if err := os.Symlink(outside, filepath.Join(dir, "static/shared")); err != nil {
		t.Fatal(err)
	}
	fsys, _ := themeFS(config.Config{ThemeDir: dir})
	if b, err := fs.ReadFile(fsys, "static/shared/secret.css"); err == nil {
		t.Fatalf("directory symlink escaped theme dir: %q", b)
	}
}

func TestRun_ServeRefusesThemeReferencingMissingAsset(t *testing.T) {
	dir := themeDir(t, map[string]string{"pages/home.html": `{{ define "content" }}{{ asset "css/nope.css" }}{{ end }}`})
	code, _, errOut := runCmd(t, map[string]string{"VOD_DATABASE_URL": "postgres://x@127.0.0.1:1/none", "VOD_THEME_DIR": dir}, "serve")
	if code != 1 || !strings.Contains(errOut, "nope.css") {
		t.Fatalf("code=%d err=%q (must fail at startup, before opening the DB)", code, errOut)
	}
}

func TestLoadEngine_DefaultLocaleComesFromConfig(t *testing.T) {
	dir := themeDir(t, map[string]string{"theme.yaml": "name: x\nversion: 1.0.0\ncontract: 1\nlocales: [en, pl]\n"})
	for def, want := range map[string]string{"pl": "/", "en": "/"} {
		e, _, err := loadEngine(config.Config{ThemeDir: dir, DefaultLocale: def})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.HomePath(def); got != want {
			t.Errorf("default %s: HomePath(%s) = %q", def, def, got)
		}
		other := map[string]string{"pl": "en", "en": "pl"}[def]
		if got := e.HomePath(other); got != "/"+other+"/" {
			t.Errorf("default %s: HomePath(%s) = %q", def, other, got)
		}
	}
}

func TestRun_ThemePreviewBindsLoopbackByDefault(t *testing.T) {
	if defaultPreviewAddr != "127.0.0.1:8081" {
		t.Fatalf("defaultPreviewAddr = %q", defaultPreviewAddr)
	}
}

func TestRun_DoctorPrintsWorkerWorstCaseStop(t *testing.T) {
	_, out, _ := runCmd(t, map[string]string{"VOD_DATABASE_URL": "postgres://x@127.0.0.1:1/none?connect_timeout=1", "VOD_SHUTDOWN_TIMEOUT": "60s"}, "doctor")
	if !strings.Contains(out, "worker_stop") || !strings.Contains(out, "1m5s") {
		t.Fatalf("doctor output lacks worst-case stop (60s+5s):\n%s", out)
	}
}

func TestRun_ServeLiveAssetsHashFollowsFileEdits(t *testing.T) {
	pool := testdb.New(t)
	dir := themeDir(t, map[string]string{"static/css/theme.css": "/* v1 */"})
	env := map[string]string{
		"VOD_DATABASE_URL": pool.Config().ConnString(),
		"VOD_HTTP_ADDR":    "127.0.0.1:18094",
		"VOD_THEME_DIR":    dir,
		"VOD_LIVE_ASSETS":  "1",
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve"}, &bytes.Buffer{}, &bytes.Buffer{}, envOf(env)) }()
	defer func() { cancel(); <-done }()
	base := "http://127.0.0.1:18094"
	for i := 0; i < 50; i++ {
		if resp, err := http.Get(base + "/healthz"); err == nil {
			resp.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	hash := func() string {
		_, body := httpGet(t, base+"/")
		m := regexp.MustCompile(`theme\.css\?v=([0-9a-f]+)`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no hashed css url in:\n%s", body)
		}
		return m[1]
	}
	before := hash()
	if err := os.WriteFile(filepath.Join(dir, "static/css/theme.css"), []byte("/* v2 */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if after := hash(); after == before {
		t.Fatal("asset hash did not change after the file was edited (live assets)")
	}
}
