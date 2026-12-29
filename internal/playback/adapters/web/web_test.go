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

func setup(svc *fakeSvc) http.Handler {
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
