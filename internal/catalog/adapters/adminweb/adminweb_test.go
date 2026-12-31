package adminweb_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/akarso/vod/internal/catalog/adapters/adminweb"
	"github.com/akarso/vod/internal/catalog/adapters/files"
	"github.com/akarso/vod/internal/catalog/adapters/postgres"
	catalogweb "github.com/akarso/vod/internal/catalog/adapters/web"
	"github.com/akarso/vod/internal/catalog/app"
	identityweb "github.com/akarso/vod/internal/identity/adapters/web"
	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
	"github.com/akarso/vod/internal/platform/i18n"
	"github.com/akarso/vod/internal/platform/theme"
	adminfs "github.com/akarso/vod/web/admin"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

type env struct {
	logs   *syncBuffer
	h      http.Handler
	media  string
	engine *theme.Engine
	rend   *admin.Renderer
}

func setup(t *testing.T) env { t.Helper(); return setupWith(t, true) }

func setupWith(t *testing.T, withImages bool) env { t.Helper(); return setupFull(t, withImages, nil) }

func setupFull(t *testing.T, withImages bool, recording func(context.Context, string) (adminweb.RecordingVM, error)) env {
	t.Helper()
	return setupAll(t, withImages, recording, true)
}

func setupAll(t *testing.T, withImages bool, recording func(context.Context, string) (adminweb.RecordingVM, error), viewerAccounts bool) env {
	t.Helper()
	pool := testdb.New(t)
	media := t.TempDir()
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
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
	rend, err := admin.New(adminfs.FS, theme.NewStatic(adminfs.FS, vendor.FS), "pl")
	if err != nil {
		t.Fatal(err)
	}
	rend.AddNav("nav.titles", "/admin/titles")
	var store app.ImageStore
	if withImages {
		s, err := files.NewImageStore(media)
		if err != nil {
			t.Fatal(err)
		}
		store = s
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	get := func() (*theme.Engine, error) { return engine, nil }
	// a clock years ahead: "this year" must come from the editor's clock, not time.Now
	clock := func() time.Time { return time.Date(2040, 6, 1, 12, 0, 0, 0, time.UTC) }
	ed := app.NewEditor(postgres.NewAdminRepo(pool, bus, time.Now), store, engine.DefaultLocale(), engine.Locales(), clock)
	so := identityweb.New(identityweb.Deps{BaseURL: "https://vod.example.pl"}).SameOrigin
	r := chi.NewRouter()
	r.Route("/admin", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler { // stands in for identity's RequireAdmin
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := admin.Principal{ID: "11111111-1111-1111-1111-111111111111", Email: "admin@example.pl", Role: "admin"}
				next.ServeHTTP(w, r.WithContext(admin.WithPrincipal(r.Context(), p)))
			})
		})
		adminweb.Routes(adminweb.Deps{Editor: ed, Admin: rend, SameOrigin: so, Engine: get, SiteName: "VOD", Log: log, Recording: recording, ViewerAccounts: viewerAccounts})(r)
	})
	if err := catalogweb.Mount(r, catalogweb.Deps{Svc: app.NewService(postgres.NewRepo(pool)), Engine: get, SiteName: "VOD", MediaDir: media, Log: log,
		NotFound: theme.NotFoundHandler(get, "VOD", log, false)}); err != nil {
		t.Fatal(err)
	}
	return env{logs: logs, h: r, media: media, engine: engine, rend: rend}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (e env) req(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if req.Method == http.MethodPost && req.Header.Get("Origin") == "" {
		req.Header.Set("Origin", "https://vod.example.pl")
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e env) get(t *testing.T, path string) *httptest.ResponseRecorder {
	return e.req(t, httptest.NewRequest("GET", path, nil))
}

func (e env) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.req(t, req)
}

func titleForm(slug, name, year, version string) url.Values {
	return url.Values{"slug": {slug}, "name.pl": {name}, "synopsis.pl": {"Opis"}, "year": {year}, "duration_min": {"90"}, "version": {version}}
}

var idRe = regexp.MustCompile(`^/admin/titles/([0-9a-f-]{36})\?ok=created$`)

// create makes a title and returns its id.
func (e env) create(t *testing.T, slug, name string) string {
	t.Helper()
	rec := e.post(t, "/admin/titles", titleForm(slug, name, "2023", ""))
	m := idRe.FindStringSubmatch(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || m == nil {
		t.Fatalf("create: %d %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	return m[1]
}

func TestTitles_CreatePRG(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	page := e.get(t, "/admin/titles/"+id+"?ok=created")
	body := page.Body.String()
	if page.Code != 200 || !strings.Contains(body, `value="Wesele"`) || !strings.Contains(body, `role="status"`) {
		t.Fatalf("edit page: %d\n%s", page.Code, body)
	}
	if !strings.Contains(body, `aria-current="page"`) || !strings.Contains(body, `href="/admin/titles"`) {
		t.Fatal("nav missing or not active")
	}
}

func TestTitles_CreateSlugFromName(t *testing.T) {
	e := setup(t)
	id := e.create(t, "", "Ogród o zmierzchu")
	if body := e.get(t, "/admin/titles/"+id).Body.String(); !strings.Contains(body, `value="ogrod-o-zmierzchu"`) {
		t.Fatalf("slug not suggested from the name:\n%s", body)
	}
}

func TestTitles_ListShowsDraftsAndPublished(t *testing.T) {
	e := setup(t)
	if body := e.get(t, "/admin/titles").Body.String(); !strings.Contains(body, "Brak tytułów") {
		t.Fatalf("empty list:\n%s", body)
	}
	e.create(t, "szkic", "Szkic")
	live := e.create(t, "wesele", "Wesele")
	if rec := e.post(t, "/admin/titles/"+live+"/publish", url.Values{"version": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("publish: %d", rec.Code)
	}
	body := e.get(t, "/admin/titles").Body.String()
	for _, want := range []string{"Szkic", "Wesele", "Opublikowany", `href="/admin/titles/` + live + `"`, `href="/admin/titles/new"`} {
		if !strings.Contains(body, want) {
			t.Errorf("list misses %q", want)
		}
	}
	if strings.Count(body, ">Szkic<") < 1 {
		t.Errorf("draft status label missing:\n%s", body)
	}
}

func TestTitles_CreateInvalidKeepsInput(t *testing.T) {
	e := setup(t)
	rec := e.post(t, "/admin/titles", titleForm("wesele", "", "1800", ""))
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("code %d", rec.Code)
	}
	for _, want := range []string{
		`value="1800"`, `value="wesele"`,
		`id="year-error"`, `id="name-pl-error"`,
		`href="#year"`, `href="#name-pl"`, `role="alert"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, id := range []string{"year", "name-pl"} {
		if !regexp.MustCompile(`id="` + id + `"[^>]*aria-describedby="[^"]*` + id + `-error"`).MatchString(body) {
			t.Errorf("field %s not described by its error", id)
		}
	}
}

func TestTitles_StaleVersionIs409(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	if rec := e.post(t, "/admin/titles/"+id, titleForm("wesele", "Pierwsza zmiana", "2023", "1")); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=saved" {
		t.Fatalf("first save: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	rec := e.post(t, "/admin/titles/"+id, titleForm("wesele", "Druga zmiana", "2023", "1"))
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "Ktoś zmienił ten tytuł w międzyczasie") {
		t.Fatalf("stale save: %d\n%s", rec.Code, body)
	}
	// the form shows the colleague's current data (and the current version); the typed
	// value is shown beside the field so it is not lost
	if !strings.Contains(body, `id="name-pl" name="name.pl" type="text" value="Pierwsza zmiana"`) || !strings.Contains(body, `name="version" value="2"`) {
		t.Fatalf("conflict form does not show current data:\n%s", body)
	}
	if !regexp.MustCompile(`class="entered"[^<]*<[^>]*>[^<]*Druga zmiana`).MatchString(body) {
		t.Fatalf("typed value not shown beside the field:\n%s", body)
	}
	if rec := e.post(t, "/admin/titles/"+id+"/publish", url.Values{"version": {"1"}}); rec.Code != http.StatusConflict {
		t.Fatalf("stale publish: %d", rec.Code)
	}
}

func TestTitles_SlugReadonlyAfterPublish(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	if !strings.Contains(e.get(t, "/admin/titles/"+id).Body.String(), `name="slug"`) {
		t.Fatal("no slug field")
	}
	e.post(t, "/admin/titles/"+id+"/publish", url.Values{"version": {"1"}})
	e.post(t, "/admin/titles/"+id+"/unpublish", url.Values{"version": {"2"}})
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !regexp.MustCompile(`<input[^>]*id="slug"[^>]*readonly`).MatchString(body) {
		t.Fatalf("slug not readonly after first publication:\n%s", body)
	}
	rec := e.post(t, "/admin/titles/"+id, titleForm("inny", "Wesele", "2023", "3"))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="slug-error"`) {
		t.Fatalf("slug change after publish: %d", rec.Code)
	}
}

func TestTitles_PublishThenVisiblePublicly(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	public, err := e.engine.Path("pl", "title", "wesele")
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get(t, public); rec.Code != http.StatusNotFound {
		t.Fatalf("draft visible publicly: %d", rec.Code)
	}
	rec := e.post(t, "/admin/titles/"+id+"/publish", url.Values{"version": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=published" {
		t.Fatalf("publish: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := e.get(t, public); rec.Code != 200 {
		t.Fatalf("published title: %d", rec.Code)
	}
	if body := e.get(t, "/admin/titles/"+id).Body.String(); !strings.Contains(body, `href="`+public+`"`) {
		t.Fatal("no link to the public page")
	}
	rec = e.post(t, "/admin/titles/"+id+"/unpublish", url.Values{"version": {"2"}})
	if rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=unpublished" {
		t.Fatalf("unpublish: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := e.get(t, public); rec.Code != http.StatusNotFound {
		t.Fatalf("unpublished title still public: %d", rec.Code)
	}
}

var pngHead = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

// pngOf is a valid w×h PNG.
func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (e env) upload(t *testing.T, id, version, filename, contentType string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("version", version)
	h := make(map[string][]string)
	h["Content-Disposition"] = []string{`form-data; name="image"; filename="` + filename + `"`}
	h["Content-Type"] = []string{contentType}
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/admin/titles/"+id+"/images", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return e.req(t, req)
}

func panelFiles(t *testing.T, media string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(filepath.Join(media, "titles"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func TestUpload_OK(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	rec := e.upload(t, id, "1", "plakat.png", "image/png", pngOf(t, 16, 9))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=image_added" {
		t.Fatalf("upload: %d %s\n%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	fs := panelFiles(t, e.media)
	if len(fs) != 1 || !strings.HasPrefix(fs[0], filepath.Join(e.media, "titles", "wesele")+"/") || !strings.HasSuffix(fs[0], ".png") {
		t.Fatalf("files = %v", fs)
	}
	rel, _ := filepath.Rel(e.media, fs[0])
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, `src="/media/`+rel+`"`) {
		t.Fatalf("thumbnail missing for %s:\n%s", rel, body)
	}
	// second image, make it first, delete the first one
	e.upload(t, id, "2", "b.png", "image/png", pngOf(t, 4, 4))
	all := panelFiles(t, e.media)
	if len(all) != 2 {
		t.Fatalf("files = %v", all)
	}
	var second string
	for _, f := range all {
		if f != fs[0] {
			second, _ = filepath.Rel(e.media, f)
		}
	}
	if rec := e.post(t, "/admin/titles/"+id+"/images/first", url.Values{"version": {"3"}, "path": {second}}); rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=image_first" {
		t.Fatalf("first: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := e.post(t, "/admin/titles/"+id+"/images/delete", url.Values{"version": {"4"}, "path": {rel}}); rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=image_deleted" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if left := panelFiles(t, e.media); len(left) != 1 {
		t.Fatalf("after delete files = %v", left)
	}
}

func TestUpload_TooLarge(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	rec := e.upload(t, id, "1", "big.png", "image/png", append(pngHead, make([]byte, 11<<20)...))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="image-error"`) {
		t.Fatalf("too large: %d\n%s", rec.Code, rec.Body.String())
	}
	if fs := panelFiles(t, e.media); len(fs) != 0 {
		t.Fatalf("files = %v", fs)
	}
}

func TestUpload_HTMLDisguisedAsJPEG(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	rec := e.upload(t, id, "1", "x.jpg", "image/jpeg", []byte("<html><script>alert(1)</script></html>"))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="image-error"`) {
		t.Fatalf("disguised html: %d", rec.Code)
	}
	if fs := panelFiles(t, e.media); len(fs) != 0 {
		t.Fatalf("files = %v", fs)
	}
}

func TestUpload_RefusalsExplainWhy(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	for name, c := range map[string]struct {
		file, ctype string
		data        []byte
		msg         string
	}{
		"webp":     {"a.webp", "image/webp", append([]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), make([]byte, 64)...), "WebP"},
		"too wide": {"a.png", "image/png", pngOf(t, app.MaxImageSide+1, 1), "8000"},
	} {
		rec := e.upload(t, id, "1", c.file, c.ctype, c.data)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="image-error"`) || !strings.Contains(rec.Body.String(), c.msg) {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body.String())
		}
	}
	if fs := panelFiles(t, e.media); len(fs) != 0 {
		t.Fatalf("files = %v", fs)
	}
}

func TestTitles_PostWithoutSameOrigin403(t *testing.T) {
	e := setup(t)
	req := httptest.NewRequest("POST", "/admin/titles", strings.NewReader(titleForm("wesele", "Wesele", "2023", "").Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	if rec := e.req(t, req); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site create: %d", rec.Code)
	}
}

func TestTitles_UnknownID404(t *testing.T) {
	e := setup(t)
	for _, p := range []string{"/admin/titles/00000000-0000-0000-0000-000000000001", "/admin/titles/nope"} {
		if rec := e.get(t, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d", p, rec.Code)
		}
	}
	if rec := e.post(t, "/admin/titles/00000000-0000-0000-0000-000000000001/publish", url.Values{"version": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("publish unknown: %d", rec.Code)
	}
}

func TestCheckFixtures_RenderAllPages(t *testing.T) {
	e := setup(t)
	if err := e.rend.Check(adminweb.CheckFixtures()); err != nil {
		t.Fatal(err)
	}
	if err := e.rend.Check(nil); err == nil {
		t.Fatal("title pages render with an empty view-model; fixtures prove nothing")
	}
}

func TestImagesDisabledMessage(t *testing.T) {
	e := setupWith(t, false)
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, "VOD_MEDIA_DIR") || strings.Contains(body, `name="image"`) {
		t.Fatalf("no media dir: page must explain and hide the upload form:\n%s", body)
	}
}

// failingBody yields the start of a multipart upload, then a read error (a full temp
// disk or a dropped connection looks the same to the handler).
type failingBody struct {
	r   io.Reader
	err error
}

func (f *failingBody) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, f.err
	}
	return n, err
}

func TestUpload_ServerSideFailureIsLoggedNotBlamedOnTheEditor(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("version", "1")
	part, _ := mw.CreateFormFile("image", "a.png")
	_, _ = part.Write(append(pngHead, make([]byte, 2<<20)...)) // over the in-memory part: spills to a temp file
	req := httptest.NewRequest("POST", "/admin/titles/"+id+"/images", &failingBody{r: bytes.NewReader(buf.Bytes()), err: errors.New("no space left on device")})
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := e.req(t, req)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "Wybierz plik") {
		t.Fatalf("server-side failure: %d\n%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(e.logs.String(), "no space left on device") {
		t.Fatalf("failure not logged:\n%s", e.logs.String())
	}
}

func TestUpload_NoFileChosen(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	rec := e.post(t, "/admin/titles/"+id+"/images", url.Values{"version": {"1"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Wybierz plik zdjęcia") {
		t.Fatalf("no file: %d", rec.Code)
	}
}

func TestTitles_YearBoundFromEditorClock(t *testing.T) {
	e := setup(t)
	if rec := e.post(t, "/admin/titles", titleForm("przyszly", "Przyszły", "2042", "")); rec.Code != http.StatusSeeOther {
		t.Fatalf("year 2042 with the editor's clock in 2040: %d", rec.Code)
	}
	rec := e.post(t, "/admin/titles", titleForm("za-daleko", "Za daleko", "2043", ""))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="year-error"`) {
		t.Fatalf("year 2043: %d", rec.Code)
	}
	// a non-number year goes through the same rule and the same message
	if rec := e.post(t, "/admin/titles", titleForm("zle", "Źle", "abc", "")); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("year abc: %d", rec.Code)
	}
}

// No video playback exists yet: the panel must not promise a "coming soon" state.
func TestTitles_NoComingSoonPromise(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	if body := e.get(t, "/admin/titles/"+id).Body.String(); strings.Contains(body, "zapowied") || strings.Contains(body, "wkrótce") {
		t.Fatal("panel promises a coming-soon state the site does not show")
	}
}

func TestTitleEdit_FreeToggle(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	if body := e.get(t, "/admin/titles/"+id).Body.String(); !strings.Contains(body, `action="/admin/titles/`+id+`/free"`) {
		t.Fatal("no free button on a title that is not free")
	}
	rec := e.post(t, "/admin/titles/"+id+"/free", url.Values{"version": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=free" {
		t.Fatalf("free: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, `action="/admin/titles/`+id+`/not-free"`) || strings.Contains(body, "viewer_accounts") {
		t.Fatal("free title: no not-free button, or the accounts note with accounts on")
	}
	stale := e.post(t, "/admin/titles/"+id+"/not-free", url.Values{"version": {"1"}})
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `name="version" value="2"`) {
		t.Fatalf("stale not-free: %d", stale.Code)
	}
	rec = e.post(t, "/admin/titles/"+id+"/not-free", url.Values{"version": {"2"}})
	if rec.Header().Get("Location") != "/admin/titles/"+id+"?ok=not_free" {
		t.Fatalf("not-free: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

// With viewer accounts off the switch still works, and the form says
// viewers need accounts to watch.
func TestTitleEdit_FreeNeedsAccountsNote(t *testing.T) {
	e := setupAll(t, true, nil, false)
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, "viewer_accounts") || !strings.Contains(body, `action="/admin/titles/`+id+`/free"`) {
		t.Fatal("accounts off: no note or no switch")
	}
}

func TestTitles_StalePublishShowsCurrentState(t *testing.T) {
	e := setup(t)
	id := e.create(t, "wesele", "Wesele")
	e.post(t, "/admin/titles/"+id+"/publish", url.Values{"version": {"1"}})
	rec := e.post(t, "/admin/titles/"+id+"/publish", url.Values{"version": {"1"}})
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, `action="/admin/titles/`+id+`/unpublish"`) || !strings.Contains(body, `name="version" value="2"`) {
		t.Fatalf("stale publish page must show the state after the lock: %d", rec.Code)
	}
}

// A suggested slug that is taken is shown in the field, so the editor sees which address clashes.
func TestTitles_TakenSuggestedSlugIsShown(t *testing.T) {
	e := setup(t)
	e.create(t, "wesele", "Wesele")
	rec := e.post(t, "/admin/titles", titleForm("", "Wesele", "2023", ""))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `name="slug" type="text" value="wesele"`) {
		t.Fatalf("taken suggestion: %d", rec.Code)
	}
}

func TestTitles_RecordingSection(t *testing.T) {
	var asked string
	rec := adminweb.RecordingVM{Enabled: true, Has: true, Name: "Wesele-final.MOV", Size: "4,5 GB", UploadedAt: "2026-12-22 12:00",
		Accept: ".mp4,.mov", ChunkBytes: 32 << 20}
	e := setupFull(t, true, func(_ context.Context, id string) (adminweb.RecordingVM, error) { asked = id; return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if asked != id {
		t.Fatalf("Recording asked for %q, want %q", asked, id)
	}
	for _, want := range []string{`aria-labelledby="rec-h"`, "Wesele-final.MOV", "4,5 GB", "2026-12-22 12:00", `id="recording"`,
		`data-title-id="` + id + `"`, `data-chunk="33554432"`, `accept=".mp4,.mov"`, "<progress", `aria-live="polite"`,
		"<noscript>", "vendor/tus.min.js", "upload.js", "data-msg-too-large="} {
		if !strings.Contains(body, want) {
			t.Errorf("edit page lacks %q", want)
		}
	}
	if pub, rec, img := strings.Index(body, `action="/admin/titles/`+id+`/publish"`), strings.Index(body, `id="rec-h"`), strings.Index(body, `id="img-h"`); pub >= rec || rec >= img {
		t.Errorf("recording section must sit between publication and images (publish %d, recording %d, images %d)", pub, rec, img)
	}
	if strings.Index(body, "upload.js") > strings.Index(body, "alpine.min.js") {
		t.Error("upload.js must load before Alpine, so its alpine:init listener is in place")
	}
	if page := e.get(t, "/admin/titles/new").Body.String(); strings.Contains(page, `id="rec-h"`) || strings.Contains(page, "tus.min.js") {
		t.Error("a title not saved yet has no recording section")
	}

	rec = adminweb.RecordingVM{Enabled: false}
	body = e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, "VOD_STORAGE_DIR") || strings.Contains(body, `id="recording"`) || strings.Contains(body, "tus.min.js") {
		t.Errorf("disabled uploads: want the VOD_STORAGE_DIR note and no file field\n%s", body)
	}

	rec = adminweb.RecordingVM{Enabled: true}
	if body = e.get(t, "/admin/titles/"+id).Body.String(); !strings.Contains(body, `id="recording"`) || strings.Contains(body, "Wesele-final.MOV") {
		t.Error("no recording yet: file field, no previous name")
	}

	e = setup(t)
	id = e.create(t, "wesele", "Wesele")
	if body := e.get(t, "/admin/titles/"+id).Body.String(); strings.Contains(body, `id="rec-h"`) {
		t.Error("Recording nil: no section")
	}
}

func TestTitles_RecordingErrorStillShowsPage(t *testing.T) {
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) {
		return adminweb.RecordingVM{}, errors.New("db down")
	})
	id := e.create(t, "wesele", "Wesele")
	rec := e.get(t, "/admin/titles/"+id)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `id="recording"`) {
		t.Fatalf("status %d; a failing recording lookup must not break the title form", rec.Code)
	}
	if !strings.Contains(e.logs.String(), "db down") {
		t.Fatal("recording lookup error not logged")
	}
}

func TestTitles_RecordingStatuses(t *testing.T) {
	var rec adminweb.RecordingVM
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	base := adminweb.RecordingVM{Enabled: true, Has: true, Name: "W.MOV", Size: "1 GB", UploadedAt: "2026-12-22 12:00"}
	cancel, retry := `action="/admin/titles/`+id+`/recording/cancel"`, `action="/admin/titles/`+id+`/recording/retry"`
	for name, c := range map[string]struct {
		vm      func(*adminweb.RecordingVM)
		want    []string
		mustNot []string
	}{
		"queued": {func(v *adminweb.RecordingVM) { v.Status, v.CanCancel = "queued", true },
			[]string{"W kolejce do przetwarzania.", cancel, `data-active="true"`, "recording.js", "<noscript><p><a href=\"/admin/titles/" + id + `">Odśwież`},
			[]string{retry}},
		"running": {func(v *adminweb.RecordingVM) { v.Status, v.Pct, v.ETA, v.CanCancel = "running", 42, "1 h 10 min", true },
			[]string{"Przetwarzanie: <span x-ref=\"pct\">42</span>%", "zostało ok. <span x-ref=\"eta\">1 h 10 min</span>", `<progress max="100" value="42"`, cancel},
			[]string{retry}},
		"running without eta": {func(v *adminweb.RecordingVM) { v.Status, v.Pct = "running", 3 },
			[]string{`x-ref="etaWrap" hidden`}, nil},
		"encoded": {func(v *adminweb.RecordingVM) {
			v.Status, v.Duration, v.Qualities, v.ThumbURL = "encoded", "2:01:33", "1080p, 720p", "/admin/recordings/a/thumb.jpg"
		}, []string{"Przetworzone: 2:01:33, jakości 1080p, 720p.", `src="/admin/recordings/a/thumb.jpg"`, `alt="Klatka z nagrania"`},
			[]string{cancel, retry, `data-active="true"`}},
		"ready": {func(v *adminweb.RecordingVM) {
			v.Status, v.Duration, v.Qualities, v.ThumbURL = "ready", "2:01:33", "1080p, 720p", "/admin/recordings/a/thumb.jpg"
		}, []string{"Gotowe do odtwarzania: 2:01:33, jakości 1080p, 720p.", `src="/admin/recordings/a/thumb.jpg"`},
			[]string{cancel, retry, `data-active="true"`, "Widzowie oglądają"}},
		"running, previous playing": {func(v *adminweb.RecordingVM) {
			v.Status, v.Pct, v.CanCancel, v.PlayingSince = "running", 40, true, "20.12.2026"
		},
			[]string{"Widzowie oglądają poprzednie nagranie (wgrane 20.12.2026)."}, []string{`class="rec-thumb"`}},
		"failed packaging": {func(v *adminweb.RecordingVM) { v.Status, v.ErrorCode, v.CanRetry = "failed", "packaging", true },
			[]string{"Pakowanie strumienia nie powiodło się.", retry}, nil},
		"failed stream check": {func(v *adminweb.RecordingVM) { v.Status, v.ErrorCode, v.CanRetry = "failed", "stream_check", true },
			[]string{"Strumień jest niekompletny.", retry}, nil},
		"failed retryable": {func(v *adminweb.RecordingVM) {
			v.Status, v.ErrorCode, v.ErrorDetail, v.CanRetry = "failed", "ffmpeg", "Error while decoding", true
		}, []string{"Błąd: FFmpeg zakończył się błędem.", "<details><summary>Szczegóły</summary><pre>Error while decoding</pre>", retry},
			[]string{cancel, "Wgraj inny plik."}},
		"failed permanent": {func(v *adminweb.RecordingVM) { v.Status, v.ErrorCode, v.UploadOther = "failed", "hdr", true },
			[]string{"Nagrania HDR nie są jeszcze obsługiwane. Wyeksportuj wersję SDR. Wgraj inny plik."},
			[]string{retry, cancel, "<details>"}},
		"cancelled": {func(v *adminweb.RecordingVM) { v.Status, v.CanRetry = "cancelled", true },
			[]string{"Anulowano.", retry}, []string{cancel}},
		"encoder down": {func(v *adminweb.RecordingVM) { v.Status, v.CanCancel, v.EncoderDown = "queued", true, true },
			[]string{"Encoder nie odpowiada; sprawdź usługę vod-encoder."}, nil},
	} {
		rec = base
		c.vm(&rec)
		body := e.get(t, "/admin/titles/"+id).Body.String()
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: page lacks %q", name, w)
			}
		}
		for _, w := range c.mustNot {
			if strings.Contains(body, w) {
				t.Errorf("%s: page has %q", name, w)
			}
		}
	}
	rec = adminweb.RecordingVM{Enabled: true}
	if body := e.get(t, "/admin/titles/"+id).Body.String(); strings.Contains(body, "recording.js") {
		t.Error("no recording: no status script")
	}
}

func subtitledRecording() adminweb.RecordingVM {
	return adminweb.RecordingVM{Enabled: true, Has: true, Name: "Wesele.MOV", Status: "ready", WarnNoSubtitles: "live", SubtitleLangs: []string{"pl", "en"},
		Subtitles: []adminweb.SubtitlesVM{
			{AssetID: "a1", List: []adminweb.SubtitleVM{{Lang: "pl", Cues: 2, UpdatedAt: "2026-12-28 10:00"}}},
			{AssetID: "a0", Playing: true, CanCopy: true},
		}}
}

func TestTitles_SubtitlesSection(t *testing.T) {
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return subtitledRecording(), nil })
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	for _, want := range []string{`id="subtitles"`, "Napisy", "Polski", "napisy: 2", "2026-12-28 10:00",
		`action="/admin/titles/` + id + `/recording/a1/subtitles"`, `action="/admin/titles/` + id + `/recording/a1/subtitles/pl/delete"`,
		`enctype="multipart/form-data"`, `name="file"`, `accept=".vtt,.srt"`, `<option value="pl">`, `<option value="en">`,
		"Napisy oglądanego nagrania", `action="/admin/titles/` + id + `/recording/a0/subtitles/copy"`,
		"Sprawdź synchronizację", "Nowe nagranie nie ma napisów, poprzednie miało."} {
		if !strings.Contains(body, want) {
			t.Errorf("edit page lacks %q", want)
		}
	}
	if strings.Contains(body, `/recording/a1/subtitles/copy"`) {
		t.Error("copy offered for a recording that has subtitles")
	}
}

func TestTitles_SubtitleErrorFlash(t *testing.T) {
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return subtitledRecording(), nil })
	id := e.create(t, "wesele", "Wesele")
	if body := e.get(t, "/admin/titles/"+id+"?sub_err=timing&sub_line=42").Body.String(); !strings.Contains(body, "Linia 42: ") {
		t.Errorf("no line in the error:\n%s", body)
	}
	if body := e.get(t, "/admin/titles/"+id+"?sub_err=too_large&sub_line=0").Body.String(); strings.Contains(body, "Linia 0") || !strings.Contains(body, "1 MB") {
		t.Errorf("whole-file error: %s", body)
	}
	if body := e.get(t, "/admin/titles/"+id+"?sub_err=<script>").Body.String(); strings.Contains(body, `role="alert">titles.`) {
		t.Error("unknown code shown as a key")
	}
	if body := e.get(t, "/admin/titles/"+id+"?ok=subtitles_saved").Body.String(); !strings.Contains(body, "Zapisano napisy.") {
		t.Error("no flash for saved subtitles")
	}
	for k, want := range map[string]string{
		"subtitles_saved_live":   "Zapisano napisy. Strumień zaktualizuje się za chwilę; widzowie, którzy już oglądają, zobaczą nowe napisy przy następnym otwarciu odtwarzacza.",
		"subtitles_deleted_live": "Usunięto napisy. Strumień zaktualizuje się za chwilę; widzowie, którzy już oglądają, przestaną je widzieć przy następnym otwarciu odtwarzacza.",
		"subtitles_copied_live":  "Skopiowano napisy z poprzedniego nagrania. Strumień zaktualizuje się za chwilę; widzowie, którzy już oglądają, zobaczą je przy następnym otwarciu odtwarzacza.",
	} {
		if body := e.get(t, "/admin/titles/"+id+"?ok="+k).Body.String(); !strings.Contains(body, want) {
			t.Errorf("no flash for %s", k)
		}
	}
}

func TestTitles_Repacking(t *testing.T) {
	rec := subtitledRecording()
	rec.Status = "repacking"
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, "Aktualizowanie strumienia (napisy)") || !strings.Contains(body, `data-active="true"`) || !strings.Contains(body, "Gotowe do odtwarzania") {
		t.Errorf("repacking page:\n%s", body)
	}
	rec.Status, rec.RepackFailed, rec.ErrorCode, rec.CanRetry = "ready", true, "stream_check", true
	body = e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, "widzowie oglądają poprzednią wersję") || !strings.Contains(body, "Strumień jest niekompletny.") || !strings.Contains(body, "/recording/retry") {
		t.Errorf("failed repack page:\n%s", body)
	}
}

// The form offers the languages the recording module accepts, not every site locale.
func TestTitles_SubtitleLangsFromRecording(t *testing.T) {
	rec := subtitledRecording()
	rec.SubtitleLangs = []string{"pl"}
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if !strings.Contains(body, `<option value="pl">`) || strings.Contains(body, `<option value="en">`) {
		t.Errorf("options: want pl only")
	}
}

// With no language subtitles can be in, the form is replaced by a note.
func TestTitles_NoSubtitleLangsHidesUpload(t *testing.T) {
	rec := subtitledRecording()
	rec.SubtitleLangs = nil
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	if strings.Contains(body, `<select id="sub-lang-`) {
		t.Error("upload form shown without languages")
	}
	if !strings.Contains(body, "Napisy można dodać tylko po polsku lub angielsku") {
		t.Error("no note about languages")
	}
}

func TestTitles_SubtitleCopiesMarked(t *testing.T) {
	rec := subtitledRecording()
	rec.Subtitles[0].List[0].FromPlaying = true
	rec.Subtitles[1].ReachesNewer = true
	rec.Subtitles[0].List[0].Behind = true
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	body := e.get(t, "/admin/titles/"+id).Body.String()
	for _, want := range []string{"kopia napisów oglądanego nagrania", "trafią też do nowszego nagrania", "ostatnia zmiana w oglądanym nagraniu nie zmieściła się"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// A title with a playing recording gets the preview button and the player's
// scripts; others get neither.
func TestTitles_PreviewButton(t *testing.T) {
	var rec adminweb.RecordingVM
	e := setupFull(t, true, func(context.Context, string) (adminweb.RecordingVM, error) { return rec, nil })
	id := e.create(t, "wesele", "Wesele")
	button := `data-title="` + id + `"`
	for name, c := range map[string]struct {
		vm   adminweb.RecordingVM
		want bool
	}{
		"ready":                     {adminweb.RecordingVM{Enabled: true, Has: true, Status: "ready"}, true},
		"repacking":                 {adminweb.RecordingVM{Enabled: true, Has: true, Status: "repacking"}, true},
		"running, previous playing": {adminweb.RecordingVM{Enabled: true, Has: true, Status: "running", PlayingSince: "20.12.2026"}, true},
		"encoded":                   {adminweb.RecordingVM{Enabled: true, Has: true, Status: "encoded"}, false},
		"queued":                    {adminweb.RecordingVM{Enabled: true, Has: true, Status: "queued"}, false},
		"none":                      {adminweb.RecordingVM{Enabled: true}, false},
	} {
		rec = c.vm
		body := e.get(t, "/admin/titles/"+id).Body.String()
		for _, w := range []string{button, ">Podgląd<", "vendor/shaka-player.ui.js", "vendor/shaka-controls.css", "preview.js"} {
			if strings.Contains(body, w) != c.want {
				t.Errorf("%s: has %q = %v, want %v", name, w, !c.want, c.want)
			}
		}
	}
}
