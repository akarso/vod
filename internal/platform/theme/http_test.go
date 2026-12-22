package theme_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

func newHandler(t *testing.T, m map[string]string) http.Handler {
	t.Helper()
	tf := custom(m)
	e := engineFor(t, tf)
	return theme.Handler(func() (*theme.Engine, error) { return e, nil }, theme.NewStatic(tf, vendor.FS), "VOD", slog.New(slog.DiscardHandler), false)
}

func do(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHandler_ServesHomePerLocale(t *testing.T) {
	h := newHandler(t, nil)
	for path, lang := range map[string]string{"/": `lang="pl"`, "/en/": `lang="en"`} {
		rec := do(h, path)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), lang) {
			t.Errorf("%s: code=%d body lacks %s", path, rec.Code, lang)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("%s: content-type %q", path, ct)
		}
	}
}

func TestHandler_EnWithoutSlashRedirects(t *testing.T) {
	if rec := do(newHandler(t, nil), "/en"); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/en/" {
		t.Fatalf("code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestHandler_UnknownPathIs404(t *testing.T) {
	if rec := do(newHandler(t, nil), "/nope"); rec.Code != 404 {
		t.Fatalf("code=%d", rec.Code)
	}
}

func TestStatic_ServesThemeAndVendor(t *testing.T) {
	h := newHandler(t, nil)
	for _, p := range []string{"/static/css/theme.css", "/static/vendor/alpine.min.js"} {
		if rec := do(h, p); rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s: code=%d", p, rec.Code)
		}
	}
}

func TestStatic_InstallationThemeOverridesDefault(t *testing.T) {
	h := newHandler(t, map[string]string{"static/css/theme.css": "/* custom */"})
	if rec := do(h, "/static/css/theme.css"); !strings.Contains(rec.Body.String(), "custom") {
		t.Fatalf("body=%q", rec.Body.String())
	}
}

func TestStatic_NoTraversalAndNoDirListing(t *testing.T) {
	h := newHandler(t, nil)
	for _, p := range []string{"/static/../theme.yaml", "/static/%2e%2e/theme.yaml", "/static/vendor/../../theme.yaml"} {
		if rec := do(h, p); rec.Code == 200 && strings.Contains(rec.Body.String(), "contract") {
			t.Errorf("%s leaked theme.yaml", p)
		}
	}
	if rec := do(h, "/static/css/"); rec.Code == 200 && strings.Contains(rec.Body.String(), "theme.css") {
		t.Error("directory listing exposed")
	}
}

func brokenPageHandler(t *testing.T, log *slog.Logger, debug bool) http.Handler {
	t.Helper()
	tf := custom(map[string]string{"pages/home.html": `{{ define "content" }}{{ .Nope }}{{ end }}`})
	e := engineFor(t, tf)
	return theme.Handler(func() (*theme.Engine, error) { return e, nil }, theme.NewStatic(tf, vendor.FS), "VOD", log, debug)
}

func TestHandler_RenderErrorIsLoggedWithoutLeakingToClient(t *testing.T) {
	var buf bytes.Buffer
	rec := do(brokenPageHandler(t, slog.New(slog.NewJSONHandler(&buf, nil)), false), "/")
	if rec.Code != 500 {
		t.Fatalf("code=%d", rec.Code)
	}
	if !strings.Contains(buf.String(), "Nope") || !strings.Contains(buf.String(), "pages/home.html") {
		t.Fatalf("render error not logged: %q", buf.String())
	}
	if strings.Contains(rec.Body.String(), "Nope") {
		t.Fatalf("error detail leaked to client: %q", rec.Body.String())
	}
}

func TestHandler_DebugShowsRenderErrorInResponse(t *testing.T) {
	rec := do(brokenPageHandler(t, slog.New(slog.DiscardHandler), true), "/")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "Nope") {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestHandler_UnknownPathRendersThemed404InLocale(t *testing.T) {
	h := newHandler(t, nil)
	for path, want := range map[string]string{"/nope": "Nie znaleziono strony", "/en/nope": "Page not found"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: code=%d body=%q", path, rec.Code, rec.Body.String())
		}
	}
}

func TestPreviewHandler_CollectionShowsOnlyItsTitles(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	h := theme.PreviewHandler(func() (*theme.Engine, error) { return e, nil }, theme.NewStatic(defaulttheme.FS, vendor.FS), "VOD", slog.New(slog.DiscardHandler))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/collections/komedia", nil))
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "Ogród o zmierzchu") || !strings.Contains(body, `aria-current="page">Komedia`) {
		t.Fatalf("code %d body %s", rec.Code, body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/catalog/no-such-title", nil))
	if rec.Code != 404 {
		t.Fatalf("unknown fixture title: %d", rec.Code)
	}
}

func TestPreviewHandler_ServesCatalogFixtures(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	h := theme.PreviewHandler(func() (*theme.Engine, error) { return e, nil }, theme.NewStatic(defaulttheme.FS, vendor.FS), "VOD", slog.New(slog.NewTextHandler(io.Discard, nil)))
	for path, want := range map[string]string{"/catalog/": "Ogród o zmierzchu", "/en/catalog/sample": "<h1>The Garden at Dusk</h1>",
		"/catalog/krzeslo": "<h1>Krzesło</h1>", "/collections/komedia": "Krzesło", "/en/collections/dramat": "Winter Journey", "/": "Ogród o zmierzchu"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
	}
}
