package httpx_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/akarso/vod/internal/platform/httpx"
)

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

func router(p pinger, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return httpx.NewRouter(httpx.Deps{Log: log, Pinger: p})
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz_AlwaysOK(t *testing.T) {
	rec := get(router(pinger{err: errors.New("db down")}, nil), "/healthz")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "ok" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestReadyz_503WhenPingFails(t *testing.T) {
	rec := get(router(pinger{err: errors.New("db down")}, nil), "/readyz")
	if rec.Code != 503 {
		t.Fatalf("code=%d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "db down") {
		t.Fatalf("readyz leaks internal error: %q", rec.Body.String())
	}
}

func TestReadyz_200WhenPingOK(t *testing.T) {
	if rec := get(router(pinger{}, nil), "/readyz"); rec.Code != 200 {
		t.Fatalf("code=%d, want 200", rec.Code)
	}
}

func TestMount_RegistersRoutes(t *testing.T) {
	h := httpx.NewRouter(httpx.Deps{
		Log:    slog.New(slog.DiscardHandler),
		Pinger: pinger{},
		Mount: func(r chi.Router) {
			r.Get("/hi", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hi")) })
		},
	})
	if rec := get(h, "/hi"); rec.Body.String() != "hi" {
		t.Fatalf("body=%q", rec.Body.String())
	}
}

func TestAccessLog_IncludesRequestIDAndStatus(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	rec := get(router(pinger{}, log), "/healthz")
	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("missing X-Request-Id header")
	}
	out := buf.String()
	if !strings.Contains(out, `"status":200`) || !strings.Contains(out, "request_id") {
		t.Fatalf("log=%q", out)
	}
}

func TestPanicInHandlerReturns500(t *testing.T) {
	h := httpx.NewRouter(httpx.Deps{
		Log: slog.New(slog.DiscardHandler), Pinger: pinger{},
		Mount: func(r chi.Router) { r.Get("/boom", func(http.ResponseWriter, *http.Request) { panic("x") }) },
	})
	if rec := get(h, "/boom"); rec.Code != 500 {
		t.Fatalf("code=%d", rec.Code)
	}
}
