package theme_test

import (
	"bytes"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/i18n"
	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
)

var update = flag.Bool("update", false, "update golden files")

func bundleFor(t *testing.T, layers ...fs.FS) *i18n.Bundle {
	t.Helper()
	b, err := i18n.Load("pl", layers)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// custom returns an installation theme overlaid on the embedded default theme.
func custom(m map[string]string) fs.FS { return theme.Overlay(files(m), defaulttheme.FS) }

func engineFor(t *testing.T, themeFS fs.FS) *theme.Engine {
	t.Helper()
	e, err := theme.NewEngine(themeFS, bundleFor(t, defaulttheme.FS, themeFS), "test")
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return e
}

func render(t *testing.T, e *theme.Engine, locale string, vm any) string {
	t.Helper()
	var buf bytes.Buffer
	if err := e.Render(&buf, "home", locale, vm); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return buf.String()
}

func TestLoadManifest_DefaultTheme(t *testing.T) {
	m, err := theme.LoadManifest(defaulttheme.FS)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "default" || m.Contract != theme.ContractVersion || len(m.Locales) != 2 {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestLoadManifest_RejectsBadYAML(t *testing.T) {
	_, err := theme.LoadManifest(files(map[string]string{"theme.yaml": "name: [unclosed"}))
	if err == nil || !strings.Contains(err.Error(), "theme.yaml") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewEngine_RejectsContract2(t *testing.T) {
	tf := custom(map[string]string{"theme.yaml": "name: x\nversion: 1.0.0\ncontract: 2\nlocales: [pl, en]\n"})
	_, err := theme.NewEngine(tf, bundleFor(t, defaulttheme.FS), "v")
	if err == nil || !strings.Contains(err.Error(), "contract") {
		t.Fatalf("err = %v, want contract error", err)
	}
}

func TestNewEngine_MissingRequiredFile(t *testing.T) {
	tf := files(map[string]string{"theme.yaml": "name: x\nversion: 1.0.0\ncontract: 1\nlocales: [pl]\n"})
	_, err := theme.NewEngine(tf, bundleFor(t), "v")
	if err == nil || !strings.Contains(err.Error(), "layouts/base.html") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewEngine_ParseErrorNamesFile(t *testing.T) {
	tf := custom(map[string]string{"pages/home.html": `{{ define "content" }}{{ end`})
	_, err := theme.NewEngine(tf, bundleFor(t, defaulttheme.FS), "v")
	if err == nil || !strings.Contains(err.Error(), "pages/home.html") {
		t.Fatalf("err = %v", err)
	}
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update): %v", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from golden (run with -update to accept)\n--- got ---\n%s", name, got)
	}
}

func TestRenderHome_Golden(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	for _, loc := range []string{"pl", "en"} {
		golden(t, "home."+loc+".html", render(t, e, loc, e.HomeVM(loc, "VOD")))
	}
}

func TestRenderHome_SetsLangAndHreflang(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	out := render(t, e, "en", e.HomeVM("en", "VOD"))
	for _, want := range []string{`<html lang="en">`, `hreflang="pl"`, `href="/"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
}

func TestRenderHome_EscapesHTML(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	vm := e.HomeVM("pl", `<script>alert(1)</script>`)
	out := render(t, e, "pl", vm)
	if strings.Contains(out, "<script>alert(1)</script>") {
		t.Fatal("site name not escaped")
	}
}

func TestRender_ThemeDirOverridesDefault(t *testing.T) {
	e := engineFor(t, custom(map[string]string{
		"pages/home.html": `{{ define "content" }}CUSTOM {{ .SiteName }}{{ end }}`,
	}))
	out := render(t, e, "pl", e.HomeVM("pl", "Teatr"))
	if !strings.Contains(out, "CUSTOM Teatr") || !strings.Contains(out, "<footer") {
		t.Fatalf("custom page not rendered inside default layout:\n%s", out)
	}
}

func TestRender_UnsupportedLocaleIsError(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	if err := e.Render(&bytes.Buffer{}, "home", "de", e.HomeVM("pl", "x")); err == nil {
		t.Fatal("want error for unsupported locale")
	}
}

func TestRender_UnknownPageIsError(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	if err := e.Render(&bytes.Buffer{}, "nope", "pl", nil); err == nil {
		t.Fatal("want error")
	}
}

func TestRender_FailureWritesNothing(t *testing.T) {
	e := engineFor(t, custom(map[string]string{"pages/home.html": `{{ define "content" }}partial {{ .Nope }}{{ end }}`}))
	var buf bytes.Buffer
	if err := e.Render(&buf, "home", "pl", e.HomeVM("pl", "x")); err == nil {
		t.Fatal("want error")
	}
	if buf.Len() != 0 {
		t.Fatalf("half-rendered output written: %q", buf.String())
	}
}

func TestAssetFunc_AddsVersionAndRejectsTraversal(t *testing.T) {
	ok := engineFor(t, custom(map[string]string{"pages/home.html": `{{ define "content" }}{{ asset "css/x.css" }}{{ end }}`}))
	if out := render(t, ok, "pl", ok.HomeVM("pl", "x")); !strings.Contains(out, "/static/css/x.css?v=test") {
		t.Fatalf("asset URL missing:\n%s", out)
	}
	bad := engineFor(t, custom(map[string]string{"pages/home.html": `{{ define "content" }}{{ asset "../secret" }}{{ end }}`}))
	if err := bad.Render(&bytes.Buffer{}, "home", "pl", bad.HomeVM("pl", "x")); err == nil {
		t.Fatal("asset with .. must fail")
	}
}

func TestT_MissingEnglishKeyFallsBackToPolish(t *testing.T) {
	tf := custom(map[string]string{
		"locales/pl.yaml": "extra: tylko pl\n",
		"pages/home.html": `{{ define "content" }}{{ t "extra" }}{{ end }}`,
	})
	e := engineFor(t, tf)
	if out := render(t, e, "en", e.HomeVM("en", "x")); !strings.Contains(out, "tylko pl") {
		t.Fatalf("no fallback:\n%s", out)
	}
}

func TestCheck_PassesForDefaultTheme(t *testing.T) {
	if errs := theme.Check(engineFor(t, defaulttheme.FS)); len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
}

func TestCheck_FailsOnBrokenTemplate(t *testing.T) {
	e := engineFor(t, custom(map[string]string{"pages/home.html": `{{ define "content" }}{{ .Nope }}{{ end }}`}))
	errs := theme.Check(e)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "pages/home.html") {
		t.Fatalf("errs = %v", errs)
	}
}
