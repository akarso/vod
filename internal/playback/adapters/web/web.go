// Package web serves the playback endpoints of the admin panel (preview)
// and of viewers (/watch): the player fetches a signed stream link and
// renews it while it plays.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/viewer"
	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

// Service is what the routes use of app.Service.
type Service interface {
	StartPreview(ctx context.Context, accountID, titleID string) (app.Grant, error)
	StartViewer(ctx context.Context, accountID, titleID string) (app.Grant, error)
	Renew(ctx context.Context, accountID string, kind domain.Kind, sid string) (app.Grant, error)
}

type Deps struct {
	Service    Service
	SameOrigin func(http.Handler) http.Handler
	Log        *slog.Logger
}

type Web struct{ d Deps }

func New(d Deps) *Web { return &Web{d: d} }

// Routes registers the endpoints, relative to /admin, for a router that
// already requires an admin session (identity's RequireAdminJSON).
func (w *Web) Routes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(w.d.SameOrigin)
		r.Post("/titles/{id}/recording/stream", w.start)
		r.Post("/stream-sessions/{sid}/renew", w.renew)
	})
}

// ViewerRoutes registers the viewer endpoints, relative to /watch, for a
// router that already requires a viewer session (identity's
// RequireViewerJSON).
func (w *Web) ViewerRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(w.d.SameOrigin)
		r.Post("/{title_id}/stream", w.watch)
		r.Post("/sessions/{sid}/renew", w.renewViewer)
	})
}

// NotFoundJSON answers 404 {"error":"not_found"}: under /watch for an
// unknown path, a wrong method, or when viewer sessions are off.
var NotFoundJSON http.Handler = http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(rw, `{"error":"not_found"}`+"\n")
})

// noViewer answers 401 {"error":"auth"} when no guard put a viewer in the
// context: the routes never run for an anonymous request.
func noViewer(rw http.ResponseWriter, r *http.Request) (viewer.Principal, bool) {
	p, ok := viewer.From(r.Context())
	if !ok || p.ID == "" {
		rw.Header().Set("Cache-Control", "no-store")
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(rw, `{"error":"auth"}`+"\n")
		return p, false
	}
	return p, true
}

func (w *Web) watch(rw http.ResponseWriter, r *http.Request) {
	p, ok := noViewer(rw, r)
	if !ok {
		return
	}
	g, err := w.d.Service.StartViewer(r.Context(), p.ID, chi.URLParam(r, "title_id"))
	w.answer(rw, r, g, err)
}

func (w *Web) renewViewer(rw http.ResponseWriter, r *http.Request) {
	p, ok := noViewer(rw, r)
	if !ok {
		return
	}
	g, err := w.d.Service.Renew(r.Context(), p.ID, domain.KindViewer, chi.URLParam(r, "sid"))
	w.answer(rw, r, g, err)
}

func (w *Web) start(rw http.ResponseWriter, r *http.Request) {
	p, _ := admin.PrincipalFrom(r.Context())
	g, err := w.d.Service.StartPreview(r.Context(), p.ID, chi.URLParam(r, "id"))
	w.answer(rw, r, g, err)
}

func (w *Web) renew(rw http.ResponseWriter, r *http.Request) {
	p, _ := admin.PrincipalFrom(r.Context())
	g, err := w.d.Service.Renew(r.Context(), p.ID, domain.KindPreview, chi.URLParam(r, "sid"))
	w.answer(rw, r, g, err)
}

type grantJSON struct {
	SID   string `json:"sid"`
	Asset string `json:"asset"`
	Base  string `json:"base"`
	TTL   int    `json:"ttl_s"`
	HLS   string `json:"hls"`
	DASH  string `json:"dash"`
}

func (w *Web) answer(rw http.ResponseWriter, r *http.Request, g app.Grant, err error) {
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Content-Type", "application/json")
	if err != nil {
		code, name := errorCode(err)
		if code == http.StatusInternalServerError {
			w.d.Log.Error("playback", "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
		}
		if errors.Is(err, app.ErrBusy) { // a 429 the client cannot tell from the limit
			w.d.Log.Warn("playback: account lock busy; answering limit", "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "account", account(r))
		}
		rw.WriteHeader(code)
		_ = json.NewEncoder(rw).Encode(map[string]string{"error": name})
		return
	}
	_ = json.NewEncoder(rw).Encode(grantJSON{
		SID: g.SID, Asset: g.AssetID, Base: g.Stream.Base, TTL: int(g.Stream.TTL.Seconds()),
		HLS: "master.m3u8", DASH: "manifest.mpd",
	})
}

// account is the signed-in viewer or admin, for logs.
func account(r *http.Request) string {
	if p, ok := viewer.From(r.Context()); ok {
		return p.ID
	}
	p, _ := admin.PrincipalFrom(r.Context())
	return p.ID
}

func errorCode(err error) (int, string) {
	switch {
	case errors.Is(err, app.ErrNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, app.ErrNoRecording):
		return http.StatusNotFound, "no_recording"
	case errors.Is(err, app.ErrForbidden):
		return http.StatusForbidden, "forbidden"
	case errors.Is(err, app.ErrGone):
		return http.StatusNotFound, "gone"
	case errors.Is(err, app.ErrLimit):
		return http.StatusTooManyRequests, "limit"
	default:
		return http.StatusInternalServerError, "server"
	}
}
