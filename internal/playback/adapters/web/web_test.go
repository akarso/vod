package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/viewer"
	playbackweb "github.com/akarso/vod/internal/playback/adapters/web"
	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

type call struct {
	op, account, arg string
	kind             domain.Kind
}

type fakeSvc struct {
	err   error
	calls []call
}

var grant = app.Grant{SID: "AAAAAAAAAAAAAAAAAAAAAA", AssetID: "a1", Stream: app.StreamURL{Base: "/stream/1/s/AAAAAAAAAAAAAAAAAAAAAA/a1/stream/", TTL: 10*time.Minute + 500*time.Millisecond}}

func (f *fakeSvc) StartPreview(_ context.Context, account, title string) (app.Grant, error) {
	f.calls = append(f.calls, call{"start", account, title, ""})
	return grant, f.err
}

func (f *fakeSvc) StartViewer(_ context.Context, account, title string) (app.Grant, error) {
	f.calls = append(f.calls, call{"watch", account, title, ""})
	return grant, f.err
}

func (f *fakeSvc) Renew(_ context.Context, account string, kind domain.Kind, sid string) (app.Grant, error) {
	f.calls = append(f.calls, call{"renew", account, sid, kind})
	return grant, f.err
}

// sameOrigin stands in for identity's guard: cross-site is refused.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(rw, "cross-site request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(rw, r)
	})
}

func setup(svc playbackweb.Service) http.Handler {
	w := playbackweb.New(playbackweb.Deps{Service: svc, SameOrigin: sameOrigin, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	r := chi.NewRouter()
	r.Route("/admin", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(rw, r.WithContext(admin.WithPrincipal(r.Context(), admin.Principal{ID: "u1", Email: "e@x.pl", Role: "editor"})))
			})
		})
		w.Routes(r)
	})
	r.Route("/watch", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(rw, r.WithContext(viewer.With(r.Context(), viewer.Principal{ID: "u1", Email: "e@x.pl"})))
			})
		})
		w.ViewerRoutes(r)
	})
	return r
}

func post(h http.Handler, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStartAndRenew(t *testing.T) {
	svc := &fakeSvc{}
	h := setup(svc)
	for _, path := range []string{"/admin/titles/t1/recording/stream", "/admin/stream-sessions/AAAAAAAAAAAAAAAAAAAAAA/renew"} {
		rec := post(h, path, "Sec-Fetch-Site", "same-origin")
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %q %q", path, rec.Code, rec.Header().Get("Cache-Control"), rec.Header().Get("Content-Type"))
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"sid": grant.SID, "asset": "a1", "base": grant.Stream.Base, "ttl_s": float64(600), "hls": "master.m3u8", "dash": "manifest.mpd"}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v", path, k, got[k], v)
			}
		}
	}
	want := []call{{"start", "u1", "t1", ""}, {"renew", "u1", "AAAAAAAAAAAAAAAAAAAAAA", domain.KindPreview}}
	if len(svc.calls) != 2 || svc.calls[0] != want[0] || svc.calls[1] != want[1] {
		t.Fatalf("calls = %+v", svc.calls)
	}
}

func TestErrorsAndCrossSite(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{app.ErrNoRecording, 404, "no_recording"},
		{app.ErrForbidden, 403, "forbidden"},
		{app.ErrGone, 404, "gone"},
		{app.ErrLimit, 429, "limit"},
		{errors.New("db down"), 500, "server"},
	} {
		rec := post(setup(&fakeSvc{err: c.err}), "/admin/stream-sessions/x/renew")
		if rec.Code != c.code || strings.TrimSpace(rec.Body.String()) != `{"error":"`+c.body+`"}` || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%v: %d %q %q", c.err, rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"))
		}
	}
	svc := &fakeSvc{}
	for _, path := range []string{"/admin/titles/t1/recording/stream", "/admin/stream-sessions/x/renew"} {
		if rec := post(setup(svc), path, "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
			t.Errorf("cross-site %s: %d", path, rec.Code)
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("service reached cross-site: %+v", svc.calls)
	}
}

func TestViewerStartAndRenew(t *testing.T) {
	svc := &fakeSvc{}
	h := setup(svc)
	for _, path := range []string{"/watch/t1/stream", "/watch/sessions/AAAAAAAAAAAAAAAAAAAAAA/renew"} {
		rec := post(h, path, "Sec-Fetch-Site", "same-origin")
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || got["sid"] != grant.SID || got["base"] != grant.Stream.Base {
			t.Fatalf("%s: %d %q %v", path, rec.Code, rec.Header().Get("Cache-Control"), got)
		}
	}
	want := []call{{"watch", "u1", "t1", ""}, {"renew", "u1", "AAAAAAAAAAAAAAAAAAAAAA", domain.KindViewer}}
	if len(svc.calls) != 2 || svc.calls[0] != want[0] || svc.calls[1] != want[1] {
		t.Fatalf("calls = %+v", svc.calls)
	}
	for _, path := range []string{"/watch/t1/stream", "/watch/sessions/x/renew"} {
		if rec := post(setup(&fakeSvc{}), path, "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
			t.Errorf("cross-site %s: %d", path, rec.Code)
		}
	}
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{app.ErrNotFound, 404, "not_found"},
		{app.ErrNoRecording, 404, "no_recording"},
		{app.ErrForbidden, 403, "forbidden"},
		{app.ErrGone, 404, "gone"},
		{app.ErrLimit, 429, "limit"},
		{app.ErrBusy, 429, "limit"},
		{errors.New("db down"), 500, "server"},
	} {
		rec := post(setup(&fakeSvc{err: c.err}), "/watch/t1/stream")
		if rec.Code != c.code || strings.TrimSpace(rec.Body.String()) != `{"error":"`+c.body+`"}` {
			t.Errorf("%v: %d %q", c.err, rec.Code, rec.Body.String())
		}
	}
}

// Fakes for a real app.Service: one session of each kind for u1.
type sessions struct{ all []domain.Session }

func (s *sessions) CreateLimited(context.Context, domain.Session, time.Time, int) error { return nil }
func (s *sessions) CountSince(context.Context, string, time.Time) (int, error)          { return 0, nil }
func (s *sessions) Get(_ context.Context, id string) (*domain.Session, error) {
	for _, x := range s.all {
		if x.ID == id {
			return &x, nil
		}
	}
	return nil, nil
}

type recordings struct{}

func (recordings) Playing(context.Context, string) (string, string, error) {
	return "a1", "stream", nil
}
func (recordings) SessionStream(context.Context, string, string, time.Duration) (app.StreamAccess, error) {
	return app.StreamAccess{AssetOK: true, DirOK: true}, nil
}

type signer struct{}

func (signer) Sign(sid, asset, dir string, _ time.Time) (app.StreamURL, error) {
	return app.StreamURL{Base: "/stream/" + sid + "/", TTL: time.Minute}, nil
}

type yes struct{}

func (yes) Published(context.Context, string) (bool, error)        { return true, nil }
func (yes) MayWatch(context.Context, string, string) (bool, error) { return true, nil }
func (yes) GrantFree(context.Context, string, string) error        { return nil }
func (yes) CanWatch(context.Context, string, string) (bool, error) { return true, nil }

// A session renews only on its own kind's route.
func TestRenew_KindsDoNotCross(t *testing.T) {
	now := time.Now()
	pv := domain.Session{ID: domain.NewSessionID(), Kind: domain.KindPreview, AccountID: "u1", TitleID: "t1", AssetID: "a1", StreamDir: "stream", CreatedAt: now}
	vw := domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: "u1", TitleID: "t1", AssetID: "a1", StreamDir: "stream", CreatedAt: now}
	svc := app.NewService(&sessions{all: []domain.Session{pv, vw}}, recordings{}, signer{}, time.Now, time.Hour).WithViewers(yes{}, yes{})
	h := setup(svc)
	for path, want := range map[string]int{
		"/admin/stream-sessions/" + pv.ID + "/renew": 200,
		"/watch/sessions/" + vw.ID + "/renew":        200,
		"/admin/stream-sessions/" + vw.ID + "/renew": 403,
		"/watch/sessions/" + pv.ID + "/renew":        403,
	} {
		if rec := post(h, path); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}

// Mounted without the viewer guard, the routes still refuse: no viewer, 401.
func TestViewerRoutes_NoViewerIs401(t *testing.T) {
	svc := &fakeSvc{}
	w := playbackweb.New(playbackweb.Deps{Service: svc, SameOrigin: sameOrigin, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	r := chi.NewRouter()
	r.Route("/watch", w.ViewerRoutes)
	for _, path := range []string{"/watch/t1/stream", "/watch/sessions/x/renew"} {
		if rec := post(r, path); rec.Code != 401 || strings.TrimSpace(rec.Body.String()) != `{"error":"auth"}` {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("service reached without a viewer: %+v", svc.calls)
	}
}

// A busy account lock is a 429 to the client and a warning with the
// account in the server log.
func TestBusyIsLogged(t *testing.T) {
	var buf strings.Builder
	w := playbackweb.New(playbackweb.Deps{Service: &fakeSvc{err: app.ErrBusy}, SameOrigin: sameOrigin, Log: slog.New(slog.NewTextHandler(&buf, nil))})
	r := chi.NewRouter()
	r.Route("/watch", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(rw, r.WithContext(viewer.With(r.Context(), viewer.Principal{ID: "u1"})))
			})
		})
		w.ViewerRoutes(r)
	})
	if rec := post(r, "/watch/t1/stream"); rec.Code != 429 || !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "account=u1") {
		t.Fatalf("%d, log %q", rec.Code, buf.String())
	}
	buf.Reset()
	w2 := playbackweb.New(playbackweb.Deps{Service: &fakeSvc{err: app.ErrLimit}, SameOrigin: sameOrigin, Log: slog.New(slog.NewTextHandler(&buf, nil))})
	r2 := chi.NewRouter()
	r2.Route("/admin", func(r chi.Router) { w2.Routes(r) })
	if rec := post(r2, "/admin/stream-sessions/x/renew"); rec.Code != 429 || buf.Len() != 0 {
		t.Fatalf("plain limit logged: %d %q", rec.Code, buf.String())
	}
}

func TestNotFoundJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	playbackweb.NotFoundJSON.ServeHTTP(rec, httptest.NewRequest("GET", "/watch/x", nil))
	if rec.Code != 404 || strings.TrimSpace(rec.Body.String()) != `{"error":"not_found"}` || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
}
