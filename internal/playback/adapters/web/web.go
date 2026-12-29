// Package web serves the admin panel's playback endpoints: the player
// fetches a signed stream link and renews it while it plays.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

// Service is what the routes use of app.Service.
type Service interface {
	StartPreview(ctx context.Context, accountID, titleID string) (app.Grant, error)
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
		rw.WriteHeader(code)
		_ = json.NewEncoder(rw).Encode(map[string]string{"error": name})
		return
	}
	_ = json.NewEncoder(rw).Encode(grantJSON{
		SID: g.SID, Asset: g.AssetID, Base: g.Stream.Base, TTL: int(g.Stream.TTL.Seconds()),
		HLS: "master.m3u8", DASH: "manifest.mpd",
	})
}

func errorCode(err error) (int, string) {
	switch {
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
