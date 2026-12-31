package web_test

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/identity/adapters/postgres"
	"github.com/akarso/vod/internal/identity/adapters/web"
	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/i18n"
	"github.com/akarso/vod/internal/platform/theme"
	"github.com/akarso/vod/internal/platform/viewer"
	adminfs "github.com/akarso/vod/web/admin"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

type mailbox struct {
	mu    sync.Mutex
	links []string
}

func (m *mailbox) SendLoginLink(_ context.Context, _, link string, _ domain.Scope, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.links = append(m.links, link)
	return nil
}

func (m *mailbox) last(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.links) == 0 {
		t.Fatal("no mail sent")
	}
	return m.links[len(m.links)-1]
}

type env struct {
	pool *pgxpool.Pool
	h    http.Handler
	w    *web.Web
	svc  *app.Service
	mail *mailbox
}

func setup(t *testing.T, viewerAccounts bool, opts ...func(*web.Deps)) env {
	t.Helper()
	pool := testdb.New(t)
	mb := &mailbox{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := app.NewService(postgres.NewRepo(pool), mb, app.Options{BaseURL: "https://vod.example.pl", ViewerAccounts: viewerAccounts, Log: log})
	rend, err := admin.New(adminfs.FS, theme.NewStatic(adminfs.FS, vendor.FS), "pl")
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
	engine.WithAccounts(viewerAccounts)
	d := web.Deps{Svc: svc, Admin: rend, AdminStatic: theme.NewStatic(adminfs.FS, vendor.FS), Engine: func() (*theme.Engine, error) { return engine, nil },
		SiteName: "VOD", ViewerAccounts: viewerAccounts, BaseURL: "https://vod.example.pl", Log: log}
	for _, o := range opts {
		o(&d)
	}
	w := web.New(d)
	r := chi.NewRouter()
	if err := w.Mount(r); err != nil {
		t.Fatal(err)
	}
	return env{pool: pool, h: r, w: w, svc: svc, mail: mb}
}

func (e env) do(method, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", "https://"+req.Host)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func tokenIn(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("token") == "" {
		t.Fatalf("bad link %q", link)
	}
	return u.Query().Get("token")
}

func (e env) adminSession(t *testing.T) *http.Cookie {
	t.Helper()
	if _, _, err := e.svc.CreateAdmin(context.Background(), "admin@example.pl", domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if rec := e.do("POST", "/admin/login", url.Values{"email": {"admin@example.pl"}}); rec.Code != 200 {
		t.Fatalf("login request: %d", rec.Code)
	}
	e.svc.Wait()
	rec := e.do("POST", "/admin/login/verify", url.Values{"token": {tokenIn(t, e.mail.last(t))}})
	c := cookieOf(rec, "vod_admin")
	if rec.Code != 303 || c == nil {
		t.Fatalf("verify: %d cookie=%v", rec.Code, c)
	}
	return c
}

func TestAdminJourney(t *testing.T) {
	e := setup(t, false)
	if rec := e.do("GET", "/admin/", nil); rec.Code != 303 || rec.Header().Get("Location") != "/admin/login" {
		t.Fatalf("panel without session: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	sess := e.adminSession(t)
	if !sess.HttpOnly || !sess.Secure || sess.SameSite != http.SameSiteLaxMode || sess.Path != "/admin" {
		t.Fatalf("cookie attributes: %+v", sess)
	}
	rec := e.do("GET", "/admin/", nil, sess)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Pulpit") || !strings.Contains(rec.Body.String(), "admin@example.pl") {
		t.Fatalf("dashboard: %d\n%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") == "" || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("headers: %v", rec.Header())
	}
	if out := e.do("POST", "/admin/logout", url.Values{}, sess); out.Code != 303 {
		t.Fatalf("logout: %d", out.Code)
	}
	if rec := e.do("GET", "/admin/", nil, sess); rec.Code != 303 {
		t.Fatalf("session must be dead after logout: %d", rec.Code)
	}
}

func TestVerifyGETDoesNotSpendTheToken(t *testing.T) {
	e := setup(t, false)
	_, _, _ = e.svc.CreateAdmin(context.Background(), "admin@example.pl", domain.RoleAdmin)
	e.do("POST", "/admin/login", url.Values{"email": {"admin@example.pl"}})
	e.svc.Wait()
	link := e.mail.last(t)
	u, _ := url.Parse(link)
	for i := 0; i < 3; i++ { // a mail scanner opening the link repeatedly
		rec := e.do("GET", u.Path+"?"+u.RawQuery, nil)
		if rec.Code != 200 || cookieOf(rec, "vod_admin") != nil || !strings.Contains(rec.Body.String(), `name="token"`) {
			t.Fatalf("GET %d: %d cookie=%v", i, rec.Code, cookieOf(rec, "vod_admin"))
		}
		if rec.Header().Get("Referrer-Policy") != "strict-origin" {
			t.Fatal("verify page must not leak the token in Referer")
		}
	}
	if rec := e.do("POST", "/admin/login/verify", url.Values{"token": {tokenIn(t, link)}}); rec.Code != 303 {
		t.Fatalf("the link must still work after GETs: %d", rec.Code)
	}
	if rec := e.do("POST", "/admin/login/verify", url.Values{"token": {tokenIn(t, link)}}); rec.Code != 401 || !strings.Contains(rec.Body.String(), "nieprawidłowy") {
		t.Fatalf("second use: %d", rec.Code)
	}
}

func TestSameAnswerForUnknownAndKnownAdmin(t *testing.T) {
	e := setup(t, false)
	_, _, _ = e.svc.CreateAdmin(context.Background(), "admin@example.pl", domain.RoleAdmin)
	a := e.do("POST", "/admin/login", url.Values{"email": {"admin@example.pl"}})
	b := e.do("POST", "/admin/login", url.Values{"email": {"stranger@example.pl"}})
	e.svc.Wait()
	if a.Code != b.Code || a.Body.String() != b.Body.String() {
		t.Fatalf("responses differ (account enumeration):\n%d %q\n%d %q", a.Code, a.Body.String(), b.Code, b.Body.String())
	}
	if len(e.mail.links) != 1 {
		t.Fatalf("mails = %d, want only the admin's", len(e.mail.links))
	}
	if rec := e.do("POST", "/admin/login", url.Values{"email": {"nonsense"}}); rec.Code != 422 || !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Fatalf("invalid address: %d", rec.Code)
	}
}

func TestCrossSitePostsRefused(t *testing.T) {
	e := setup(t, false)
	sess := e.adminSession(t)
	for _, hdr := range []map[string]string{{"Origin": "https://evil.example"}, {"Sec-Fetch-Site": "cross-site"}, {}} {
		req := httptest.NewRequest("POST", "/admin/logout", strings.NewReader(""))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		req.AddCookie(sess)
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("%v: %d, want 403", hdr, rec.Code)
		}
	}
	if rec := e.do("GET", "/admin/", nil, sess); rec.Code != 200 {
		t.Fatal("session must survive refused CSRF attempts")
	}
}

func TestViewerRoutesAbsentWithoutFlag(t *testing.T) {
	e := setup(t, false)
	for _, p := range []string{"/account/login", "/en/account/login", "/account", "/account/login/verify"} {
		if rec := e.do("GET", p, nil); rec.Code != 404 {
			t.Errorf("%s: %d, want 404 with viewer_accounts off", p, rec.Code)
		}
	}
	if rec := e.do("POST", "/account/login", url.Values{"email": {"a@b.pl"}}); rec.Code != 404 && rec.Code != 405 {
		t.Errorf("POST /account/login: %d", rec.Code)
	}
}

func TestViewerJourneyWithFlag(t *testing.T) {
	e := setup(t, true)
	form := e.do("GET", "/en/account/login", nil)
	if form.Code != 200 || !strings.Contains(form.Body.String(), "Sign in") || strings.Contains(form.Body.String(), `rel="canonical"`) {
		t.Fatalf("form: %d", form.Code)
	}
	if rec := e.do("POST", "/en/account/login", url.Values{"email": {"New@Example.pl"}}); rec.Code != 200 || !strings.Contains(rec.Body.String(), "check your mailbox") && !strings.Contains(rec.Body.String(), "Check your mailbox") {
		t.Fatalf("sent page: %d\n%s", rec.Code, rec.Body.String())
	}
	e.svc.Wait()
	link := e.mail.last(t)
	if !strings.HasPrefix(link, "https://vod.example.pl/en/account/login/verify?token=") {
		t.Fatalf("link = %q", link)
	}
	rec := e.do("POST", "/en/account/login/verify", url.Values{"token": {tokenIn(t, link)}})
	c := cookieOf(rec, "vod_session")
	if rec.Code != 303 || c == nil || rec.Header().Get("Location") != "/en/account" || c.Path != "/" {
		t.Fatalf("verify: %d %q cookie=%+v", rec.Code, rec.Header().Get("Location"), c)
	}
	acct := e.do("GET", "/en/account", nil, c)
	if acct.Code != 200 || !strings.Contains(acct.Body.String(), "new@example.pl") {
		t.Fatalf("account: %d\n%s", acct.Code, acct.Body.String())
	}
	// a viewer session is no admin session, even if the cookie value is replayed
	if rec := e.do("GET", "/admin/", nil, &http.Cookie{Name: "vod_admin", Value: c.Value}); rec.Code != 303 {
		t.Fatalf("viewer session opened the admin panel: %d", rec.Code)
	}
	if rec := e.do("GET", "/account", nil); rec.Code != 303 || rec.Header().Get("Location") != "/account/login" {
		t.Fatalf("account without session: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := e.do("POST", "/en/account/logout", url.Values{}, c); rec.Code != 303 {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec := e.do("GET", "/en/account", nil, c); rec.Code != 303 {
		t.Fatalf("session alive after logout: %d", rec.Code)
	}
}

func TestAdminStaticAndListing(t *testing.T) {
	e := setup(t, false)
	if rec := e.do("GET", "/admin/static/admin.css", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "--c-primary") {
		t.Fatalf("css: %d", rec.Code)
	}
	if rec := e.do("GET", "/admin/static/vendor/alpine.min.js", nil); rec.Code != 200 {
		t.Fatalf("alpine: %d", rec.Code)
	}
	if rec := e.do("GET", "/admin/static/", nil); rec.Code != 404 {
		t.Fatalf("listing: %d", rec.Code)
	}
}

func TestOriginMatchesPublicOriginOrHost(t *testing.T) {
	e := setup(t, false)
	sess := e.adminSession(t)
	try := func(origin string) int {
		req := httptest.NewRequest("POST", "/admin/logout", strings.NewReader(""))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.Host = "vod.example.pl" // nginx passes Host without the port
		req.AddCookie(sess)
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := try("https://evil.example"); code != 403 {
		t.Fatalf("evil origin: %d", code)
	}
	if code := try("http://vod.example.pl"); code != 403 { // right host, wrong scheme for an https site
		t.Fatalf("plain-http origin: %d", code)
	}
	if code := try("https://vod.example.pl"); code != 303 {
		t.Fatalf("matching origin: %d", code)
	}
}

func TestOriginMatchesConfiguredBaseURLWithPort(t *testing.T) {
	e := setup(t, false)
	sess := e.adminSession(t)
	req := httptest.NewRequest("POST", "/admin/logout", strings.NewReader(""))
	req.Header.Set("Origin", "https://vod.example.pl") // equals BaseURL; Host differs (internal name)
	req.Host = "vod:8080"
	req.AddCookie(sess)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 303 {
		t.Fatalf("public origin must be accepted: %d", rec.Code)
	}
}

func TestAdminRoutes_MountedUnderAdmin(t *testing.T) {
	var got admin.Principal
	e := setup(t, false, func(d *web.Deps) {
		d.Admin.AddNav("nav.dashboard", "/admin/titles")
		d.AdminRoutes = func(r chi.Router) {
			r.Get("/titles", func(rw http.ResponseWriter, r *http.Request) {
				got, _ = admin.PrincipalFrom(r.Context())
				_, _ = io.WriteString(rw, "titles page")
			})
		}
	})
	if rec := e.do("GET", "/admin/titles", nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/login" {
		t.Fatalf("anonymous: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	c := e.adminSession(t)
	rec := e.do("GET", "/admin/titles", nil, c)
	if rec.Code != 200 || rec.Body.String() != "titles page" || got.Email != "admin@example.pl" {
		t.Fatalf("signed in: %d %q principal=%+v", rec.Code, rec.Body.String(), got)
	}
	if rec.Header().Get("Cache-Control") == "" {
		t.Error("module routes miss the panel's no-store headers")
	}
	dash := e.do("GET", "/admin/", nil, c).Body.String()
	if !strings.Contains(dash, `href="/admin/titles"`) || !strings.Contains(dash, `<a href="/admin/" aria-current="page">`) {
		t.Fatalf("dashboard nav does not come from the renderer:\n%s", dash)
	}
}

// The upload endpoints are module routes too: without a session no byte
// reaches them, whatever the method.
func TestAdminRoutes_UploadsNeedSession(t *testing.T) {
	reached := 0
	e := setup(t, false, func(d *web.Deps) {
		d.AdminRoutes = func(r chi.Router) {
			h := func(http.ResponseWriter, *http.Request) { reached++ }
			r.Post("/uploads/", h)
			r.Head("/uploads/{id}", h)
			r.Patch("/uploads/{id}", h)
			r.Delete("/uploads/{id}", h)
		}
	})
	for _, m := range []struct{ method, path string }{
		{"POST", "/admin/uploads/"}, {"HEAD", "/admin/uploads/abc"}, {"PATCH", "/admin/uploads/abc"}, {"DELETE", "/admin/uploads/abc"},
	} {
		rec := e.do(m.method, m.path, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/login" {
			t.Errorf("anonymous %s %s: %d %q", m.method, m.path, rec.Code, rec.Header().Get("Location"))
		}
	}
	if reached != 0 {
		t.Fatalf("upload handlers reached %d times without a session", reached)
	}
}

func TestSameOrigin_Exported(t *testing.T) {
	w := web.New(web.Deps{BaseURL: "https://vod.example.pl"})
	h := w.SameOrigin(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(204) }))
	req := httptest.NewRequest("POST", "/admin/titles", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST: %d", rec.Code)
	}
}

// JSON routes (the player's fetches) get 401 JSON instead of a redirect to the
// login page, and the role is checked on every request.
func TestAdminJSONRoutes_401AndRoleRecheck(t *testing.T) {
	reached := 0
	e := setup(t, false, func(d *web.Deps) {
		d.AdminJSONRoutes = func(r chi.Router) {
			r.Post("/stream-sessions/{sid}/renew", func(rw http.ResponseWriter, r *http.Request) {
				if p, ok := admin.PrincipalFrom(r.Context()); ok && p.Email == "admin@example.pl" {
					reached++
				}
				rw.WriteHeader(204)
			})
		}
	})
	path := "/admin/stream-sessions/x/renew"
	check401 := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != 401 || rec.Header().Get("Content-Type") != "application/json" || strings.TrimSpace(rec.Body.String()) != `{"error":"auth"}` || rec.Header().Get("Location") != "" {
			t.Errorf("%s: %d %q %q", name, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
	check401("anonymous", e.do("POST", path, nil))
	check401("bad cookie", e.do("POST", path, nil, &http.Cookie{Name: "vod_admin", Value: "nope"}))
	c := e.adminSession(t)
	if rec := e.do("POST", path, nil, c); rec.Code != 204 || reached != 1 {
		t.Fatalf("signed in: %d reached=%d", rec.Code, reached)
	}
	if rec := e.do("POST", path, nil, c); rec.Header().Get("Cache-Control") == "" {
		t.Error("JSON routes miss the panel's no-store headers")
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE users SET role = NULL WHERE email = 'admin@example.pl'`); err != nil {
		t.Fatal(err)
	}
	check401("role revoked", e.do("POST", path, nil, c))
	if reached != 2 {
		t.Fatalf("reached = %d after the role was revoked", reached)
	}
}

func (e env) viewerSession(t *testing.T, email string) *http.Cookie {
	t.Helper()
	if rec := e.do("POST", "/account/login", url.Values{"email": {email}}); rec.Code != 200 {
		t.Fatalf("login request: %d", rec.Code)
	}
	e.svc.Wait()
	c := cookieOf(e.do("POST", "/account/login/verify", url.Values{"token": {tokenIn(t, e.mail.last(t))}}), "vod_session")
	if c == nil {
		t.Fatal("no viewer cookie")
	}
	return c
}

func TestRequireViewerJSON(t *testing.T) {
	e := setup(t, true)
	var got viewer.Principal
	h := e.w.RequireViewerJSON(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		got, _ = viewer.From(r.Context())
		rw.WriteHeader(204)
	}))
	call := func(cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/watch/x/stream", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	check401 := func(name string, rec *httptest.ResponseRecorder, cleared bool) {
		t.Helper()
		if rec.Code != 401 || rec.Header().Get("Content-Type") != "application/json" || strings.TrimSpace(rec.Body.String()) != `{"error":"auth"}` ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q %q cache %q", name, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), rec.Header().Get("Cache-Control"))
		}
		if c := cookieOf(rec, "vod_session"); cleared != (c != nil && c.MaxAge < 0) {
			t.Errorf("%s: cookie cleared = %v, want %v", name, c != nil, cleared)
		}
	}
	check401("anonymous", call(), false)
	check401("bad cookie", call(&http.Cookie{Name: "vod_session", Value: "nope"}), true)
	check401("admin cookie only", call(e.adminSession(t)), false)
	c := e.viewerSession(t, "Widz@Example.pl")
	if rec := call(c); rec.Code != 204 || got.Email != "widz@example.pl" || got.ID == "" {
		t.Fatalf("viewer: %d %+v", rec.Code, got)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE users SET disabled = true WHERE email = 'widz@example.pl'`); err != nil {
		t.Fatal(err)
	}
	check401("disabled account", call(c), true)
}
