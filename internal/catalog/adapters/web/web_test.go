package web_test

import (
	"context"
	"encoding/xml"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/catalog/adapters/postgres"
	"github.com/akarso/vod/internal/catalog/adapters/seed"
	"github.com/akarso/vod/internal/catalog/adapters/web"
	"github.com/akarso/vod/internal/catalog/app"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/i18n"
	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

const doc = `
contributors:
  - {slug: jan, name: Jan Kowalski}
collections:
  - {slug: dramat, position: 1, names: {pl: Dramat, en: Drama}}
titles:
  - slug: wesele
    year: 2019
    duration_min: 120
    published: true
    translations:
      pl: {name: Wesele, synopsis: "Wesele <b>w</b> Bronowicach."}
      en: {name: The Wedding, synopsis: A wedding.}
    images: [wesele.jpg]
    credits: [{contributor: jan, role: director}]
    collections: [dramat]
  - slug: lalka
    published: true
    translations: {pl: {name: Lalka}}
  - slug: szkic
    published: false
    translations: {pl: {name: Szkic}}
`

func setup(t *testing.T) (http.Handler, string) {
	t.Helper()
	h, media, _ := setupWith(t, -1, 0)
	return h, media
}

func setupWith(t *testing.T, ttl time.Duration, maxURLs int) (http.Handler, string, *pgxpool.Pool) {
	t.Helper()
	return setupDoc(t, doc, ttl, maxURLs)
}

func setupDoc(t *testing.T, doc string, ttl time.Duration, maxURLs int) (http.Handler, string, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	media := t.TempDir()
	if err := os.WriteFile(filepath.Join(media, "wesele.jpg"), []byte("JPEG"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := seed.Parse(strings.NewReader(doc), seed.Options{DefaultLocale: "pl", Locales: []string{"pl", "en"}, MediaDir: media})
	if err != nil {
		t.Fatal(err)
	}
	if err := postgres.Import(context.Background(), pool, d); err != nil {
		t.Fatal(err)
	}
	bundle, err := i18n.Load("pl", []fs.FS{defaulttheme.FS})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := theme.NewEngine(defaulttheme.FS, bundle, theme.NewStatic(defaulttheme.FS, vendor.FS))
	if err != nil {
		t.Fatal(err)
	}
	engine.WithBaseURL("https://vod.example.pl")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	get := func() (*theme.Engine, error) { return engine, nil }
	r := chi.NewRouter()
	if err := web.Mount(r, web.Deps{
		Svc: app.NewService(postgres.NewRepo(pool)), Engine: get, SiteName: "VOD", MediaDir: media, Log: log,
		NotFound: theme.NotFoundHandler(get, "VOD", log, false), SitemapTTL: ttl, MaxSitemapURLs: maxURLs,
	}); err != nil {
		t.Fatal(err)
	}
	return r, media, pool
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestCatalogList(t *testing.T) {
	h, _ := setup(t)
	pl := get(h, "/catalog/")
	if pl.Code != 200 {
		t.Fatalf("code %d", pl.Code)
	}
	body := pl.Body.String()
	for _, want := range []string{`<a href="/catalog/wesele">`, `Wesele`, `Lalka`, `src="/media/wesele.jpg"`, `Dramat`, `lang="pl"`, `Wesele &lt;b&gt;w&lt;/b&gt; Bronowicach.`} {
		if !strings.Contains(body, want) {
			t.Errorf("pl list missing %q", want)
		}
	}
	if strings.Contains(body, "Szkic") {
		t.Error("draft leaked into the list")
	}
	en := get(h, "/en/catalog/").Body.String()
	// EN has a translation for wesele, falls back to PL for lalka
	for _, want := range []string{`The Wedding`, `Lalka`, `href="/en/catalog/wesele"`, `Drama`} {
		if !strings.Contains(en, want) {
			t.Errorf("en list missing %q", want)
		}
	}
	if rec := get(h, "/catalog"); rec.Code != 301 || rec.Header().Get("Location") != "/catalog/" {
		t.Errorf("/catalog: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCollectionPage(t *testing.T) {
	h, _ := setup(t)
	body := get(h, "/collections/dramat").Body.String()
	if !strings.Contains(body, "Wesele") || strings.Contains(body, "Lalka") {
		t.Fatalf("collection should list only its titles:\n%s", body)
	}
	if !strings.Contains(body, `aria-current="page"`) || !strings.Contains(body, `<link rel="canonical" href="https://vod.example.pl/collections/dramat">`) {
		t.Fatalf("active marker / canonical missing:\n%s", body)
	}
	if rec := get(h, "/collections/nie-ma"); rec.Code != 404 {
		t.Fatalf("unknown collection: %d", rec.Code)
	}
}

func TestTitlePage(t *testing.T) {
	h, _ := setup(t)
	rec := get(h, "/en/catalog/wesele")
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	for _, want := range []string{
		`<h1>The Wedding</h1>`, `A wedding.`, `Director`, `Jan Kowalski`, `120 min`, `2019`,
		`<link rel="canonical" href="https://vod.example.pl/en/catalog/wesele">`,
		`hreflang="pl" href="https://vod.example.pl/catalog/wesele"`,
		`<meta property="og:image" content="https://vod.example.pl/media/wesele.jpg">`,
		`<meta name="description" content="A wedding.">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\n%s", want, body)
		}
	}
	// default locale and HTML in the synopsis is escaped
	pl := get(h, "/catalog/wesele").Body.String()
	if strings.Contains(pl, "<b>w</b>") || !strings.Contains(pl, "&lt;b&gt;w&lt;/b&gt;") {
		t.Errorf("synopsis not escaped:\n%s", pl)
	}
	// fallback: no EN translation of lalka -> PL text, not an empty page
	if l := get(h, "/en/catalog/lalka"); l.Code != 200 || !strings.Contains(l.Body.String(), "<h1>Lalka</h1>") {
		t.Errorf("fallback failed: %d", l.Code)
	}
}

func TestTitleNotFoundAndDraft(t *testing.T) {
	h, _ := setup(t)
	for _, p := range []string{"/catalog/szkic", "/catalog/nie-ma", "/en/catalog/szkic", "/catalog/%2e%2e"} {
		rec := get(h, p)
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), "<html") {
			t.Errorf("%s: code=%d (want themed 404)", p, rec.Code)
		}
	}
}

func TestSitemapAndRobots(t *testing.T) {
	h, _ := setup(t)
	rec := get(h, "/sitemap.xml")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/xml") {
		t.Fatalf("code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var sm struct {
		URLs []struct {
			Loc   string `xml:"loc"`
			Links []struct {
				Hreflang string `xml:"hreflang,attr"`
				Href     string `xml:"href,attr"`
			} `xml:"http://www.w3.org/1999/xhtml link"`
		} `xml:"url"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &sm); err != nil {
		t.Fatalf("%v\n%s", err, rec.Body.String())
	}
	locs := map[string]int{}
	for _, u := range sm.URLs {
		locs[u.Loc] = len(u.Links)
	}
	for _, want := range []string{"https://vod.example.pl/", "https://vod.example.pl/en/", "https://vod.example.pl/catalog/", "https://vod.example.pl/catalog/wesele", "https://vod.example.pl/en/catalog/wesele", "https://vod.example.pl/collections/dramat"} {
		if n, ok := locs[want]; !ok || n < 2 {
			t.Errorf("sitemap: %s present=%v alternates=%d", want, ok, n)
		}
	}
	if _, ok := locs["https://vod.example.pl/catalog/szkic"]; ok {
		t.Error("draft in sitemap")
	}
	rb := get(h, "/robots.txt").Body.String()
	if !strings.Contains(rb, "Sitemap: https://vod.example.pl/sitemap.xml") {
		t.Errorf("robots = %q", rb)
	}
}

func TestMedia(t *testing.T) {
	h, media := setup(t)
	if rec := get(h, "/media/wesele.jpg"); rec.Code != 200 || rec.Body.String() != "JPEG" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/media/", "/media/nie-ma.jpg", "/media/..%2f..%2fetc%2fpasswd"} {
		if rec := get(h, p); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	// a symlink leaving media_dir is not served
	secret := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(secret, []byte("SECRET"), 0o644)
	if err := os.Symlink(secret, filepath.Join(media, "leak.txt")); err != nil {
		t.Fatal(err)
	}
	if rec := get(h, "/media/leak.txt"); rec.Code != 404 || strings.Contains(rec.Body.String(), "SECRET") {
		t.Fatalf("symlink escape: %d %q", rec.Code, rec.Body.String())
	}
}

func TestMalformedAndDoubleEncodedSlugsAre404(t *testing.T) {
	h, _ := setup(t)
	for _, p := range []string{"/collections/%25zz", "/catalog/%2577esele", "/en/catalog/%2577esele", "/collections/%2564ramat", "/catalog/%25zz"} {
		if rec := get(h, p); rec.Code != 404 {
			t.Errorf("%s: code=%d, want 404", p, rec.Code)
		}
	}
	if rec := get(h, "/catalog/%77esele"); rec.Code != 200 {
		t.Errorf("single-encoded slug must still work: %d", rec.Code)
	}
}

func TestMediaServesOnlyImagesWithNosniff(t *testing.T) {
	h, media := setup(t)
	if err := os.WriteFile(filepath.Join(media, "x.html"), []byte("<script>1</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := get(h, "/media/x.html"); rec.Code != 404 {
		t.Errorf("html must not be served: %d", rec.Code)
	}
	if rec := get(h, "/media/wesele.jpg"); rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing nosniff: %v", rec.Header())
	}
}

func TestFallbackLanguagePageIsNotAnnouncedAsTranslation(t *testing.T) {
	h, _ := setup(t)
	body := get(h, "/en/catalog/lalka").Body.String() // lalka has no EN translation
	if !strings.Contains(body, `<link rel="canonical" href="https://vod.example.pl/catalog/lalka">`) {
		t.Errorf("fallback page must canonicalize to the PL URL:\n%s", body)
	}
	if strings.Contains(body, `hreflang="en"`) {
		t.Errorf("fallback page must not be announced as an EN version:\n%s", body)
	}
	if !strings.Contains(body, `hreflang="pl" href="https://vod.example.pl/catalog/lalka"`) {
		t.Errorf("PL version must still be announced")
	}
	// a fully translated title announces both languages
	w := get(h, "/catalog/wesele").Body.String()
	if !strings.Contains(w, `hreflang="en" href="https://vod.example.pl/en/catalog/wesele"`) {
		t.Errorf("translated title must announce EN:\n%s", w)
	}
}

func TestSitemapOmitsUntranslatedLocales(t *testing.T) {
	h, _ := setup(t)
	sm := get(h, "/sitemap.xml").Body.String()
	if strings.Contains(sm, "/en/catalog/lalka") {
		t.Error("untranslated EN URL in sitemap")
	}
	if !strings.Contains(sm, "<loc>https://vod.example.pl/catalog/lalka</loc>") || !strings.Contains(sm, "<loc>https://vod.example.pl/en/catalog/wesele</loc>") {
		t.Errorf("expected URLs missing:\n%s", sm)
	}
}

func TestSitemapIsCachedAndBounded(t *testing.T) {
	h, _, pool := setupWith(t, time.Hour, 0)
	first := get(h, "/sitemap.xml").Body.String()
	if _, err := pool.Exec(context.Background(), `UPDATE titles SET published = false WHERE slug = 'lalka'`); err != nil {
		t.Fatal(err)
	}
	if again := get(h, "/sitemap.xml").Body.String(); again != first || !strings.Contains(again, "/catalog/lalka") {
		t.Fatal("second request within the TTL must be served from cache")
	}
	h2, _, _ := setupWith(t, -1, 3)
	if n := strings.Count(get(h2, "/sitemap.xml").Body.String(), "<url>"); n != 3 {
		t.Fatalf("limit 3 -> %d urls", n)
	}
}

func TestHome_PL(t *testing.T) {
	h, _ := setup(t)
	rec := get(h, "/")
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Wesele", "Dramat", `href="/collections/dramat"`, "Wesele &lt;b&gt;w&lt;/b&gt; Bronowicach."} {
		if !strings.Contains(body, want) {
			t.Errorf("home missing %q", want)
		}
	}
	if strings.Contains(body, "Szkic") {
		t.Error("draft leaked onto the home page")
	}
}

func TestHome_EN(t *testing.T) {
	h, _ := setup(t)
	body := get(h, "/en/").Body.String()
	for _, want := range []string{"The Wedding", "Drama", `href="/en/collections/dramat"`} {
		if !strings.Contains(body, want) {
			t.Errorf("en home missing %q", want)
		}
	}
}

// lalka has no English text and no collection, so it shows in the all-titles row in Polish.
func TestHome_EnglishFallsBackToPolishWhole(t *testing.T) {
	h, _, _ := setupDoc(t, `
titles:
  - slug: lalka
    published: true
    translations: {pl: {name: Lalka, synopsis: Powieść Prusa.}}
`, -1, 0)
	body := get(h, "/en/").Body.String()
	for _, want := range []string{"Lalka", "Powieść Prusa."} {
		if !strings.Contains(body, want) {
			t.Errorf("en home missing %q", want)
		}
	}
}

func TestHome_NoImages(t *testing.T) {
	h, _, _ := setupDoc(t, `
titles:
  - slug: lalka
    published: true
    translations: {pl: {name: Lalka}}
`, -1, 0)
	rec := get(h, "/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Lalka") {
		t.Fatalf("code %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `src="/media/`) {
		t.Error("an image without a picture file")
	}
}

func TestHome_EmptyCatalog(t *testing.T) {
	h, _, _ := setupDoc(t, "titles: []\n", -1, 0)
	rec := get(h, "/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Spektakle i filmy online") {
		t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
	}
}
