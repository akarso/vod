package theme_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

func homeFixture(t *testing.T, e *theme.Engine, loc string) theme.HomeVM {
	t.Helper()
	vm, err := e.Fixture("home", loc)
	if err != nil {
		t.Fatal(err)
	}
	return vm.(theme.HomeVM)
}

func TestRenderHomeFixture_Golden(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	for _, loc := range []string{"pl", "en"} {
		golden(t, "home_rows."+loc+".html", render(t, e, loc, homeFixture(t, e, loc)))
	}
}

func TestFixture_HomeHasFeaturedAndRows(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	vm := homeFixture(t, e, "pl")
	if vm.Featured == nil || len(vm.Rows) != 2 {
		t.Fatalf("featured=%v rows=%d", vm.Featured, len(vm.Rows))
	}
	for _, r := range vm.Rows {
		if len(r.Titles) < 1 || len(r.Titles) > 6 || r.URL == "" || r.Heading == "" {
			t.Fatalf("row %+v", r)
		}
		for _, c := range r.Titles {
			if !strings.HasPrefix(c.Poster, "/static/preview/") || c.Teaser == "" {
				t.Errorf("card %q: poster %q teaser %q", c.Name, c.Poster, c.Teaser)
			}
		}
	}
}

func TestFixture_CatalogHasSixCards(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	vm, err := e.Fixture("catalog", "pl")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(vm.(theme.CatalogVM).Titles); n != 6 {
		t.Fatalf("catalog fixture has %d cards, want 6", n)
	}
}

func TestFixture_TitleHasImagesAndCredits(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	vm, err := e.Fixture("title", "pl")
	if err != nil {
		t.Fatal(err)
	}
	tv := vm.(theme.TitleVM)
	if len(tv.Images) != 3 || len(tv.Credits) != 3 {
		t.Fatalf("images=%d credits=%d", len(tv.Images), len(tv.Credits))
	}
	for _, im := range tv.Images {
		if im.Alt == "" || !strings.HasPrefix(im.URL, "/static/preview/") {
			t.Errorf("image %+v", im)
		}
	}
}

func TestFixture_TextsDifferPerLocale(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	pl, en := homeFixture(t, e, "pl"), homeFixture(t, e, "en")
	if pl.Featured.Name == en.Featured.Name || pl.Rows[0].Heading == en.Rows[0].Heading {
		t.Fatalf("pl %q/%q en %q/%q", pl.Featured.Name, pl.Rows[0].Heading, en.Featured.Name, en.Rows[0].Heading)
	}
}

func TestPreview_HomeUsesFixture(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	h := theme.PreviewHandler(func() (*theme.Engine, error) { return e, nil }, theme.NewStatic(defaulttheme.FS, vendor.FS), "VOD", slog.New(slog.DiscardHandler))
	want := homeFixture(t, e, "pl").Featured.Name
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("code %d, home lacks %q", rec.Code, want)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/preview/title-1.jpg", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("placeholder: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestPreview_UsesConfiguredSiteName(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	h := theme.PreviewHandler(func() (*theme.Engine, error) { return e, nil }, theme.NewStatic(defaulttheme.FS, vendor.FS), "Teatr Polonia", slog.New(slog.DiscardHandler))
	for _, path := range []string{"/", "/catalog/", "/catalog/krzeslo", "/collections/dramat", "/account/login"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if !strings.Contains(rec.Body.String(), "Teatr Polonia</a>") {
			t.Errorf("%s: header lacks the site name", path)
		}
	}
}

func TestFixture_TitleRolesAreTranslated(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	vm, err := e.Fixture("title", "pl")
	if err != nil {
		t.Fatal(err)
	}
	if got := vm.(theme.TitleVM).Credits[0].Role; got != "Reżyseria" {
		t.Fatalf("role = %q, want Reżyseria", got)
	}
}
