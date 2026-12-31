package main

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/platform/config"
	playbackpg "github.com/akarso/vod/internal/playback/adapters/postgres"
	"github.com/akarso/vod/internal/playback/adapters/securelink"
	playbackweb "github.com/akarso/vod/internal/playback/adapters/web"
	playbackapp "github.com/akarso/vod/internal/playback/app"
)

// newPlayback builds the preview and viewer endpoints (access: who may
// watch, the entitlement module). Without storage_dir there
// are no recordings to play (nil, nil); with it the stream secret is required,
// or every stream link would be refused by nginx.
func newPlayback(cfg config.Config, pool *pgxpool.Pool, sameOrigin func(http.Handler) http.Handler, access playbackapp.Access, log *slog.Logger) (*playbackweb.Web, error) {
	if cfg.StorageDir == "" {
		return nil, nil
	}
	if cfg.StreamSecret == "" {
		return nil, errors.New("stream_secret is required with storage_dir (nginx checks stream links with it); set VOD_STREAM_SECRET, see deploy/README.md")
	}
	signer, err := securelink.New(cfg.StreamSecret, cfg.StreamTTL)
	if err != nil {
		return nil, err
	}
	st, err := mediafiles.NewStorage(cfg.StorageDir)
	if err != nil {
		return nil, err
	}
	// What vod doctor fetches through nginx. Diagnostics only: the site must
	// not stay down over it (doctor reports the missing file).
	if err := st.WriteStreamCheck(); err != nil {
		log.Warn("cannot write the stream check file; vod doctor will report stream_nginx", "error", err)
	}
	svc := playbackapp.NewService(playbackpg.NewSessions(pool), playbackpg.NewRecordings(pool), signer, time.Now, cfg.StreamGrace).
		WithViewers(playbackpg.NewTitles(pool), access)
	return playbackweb.New(playbackweb.Deps{Service: svc, SameOrigin: sameOrigin, Log: log}), nil
}

// mountWatch reserves /watch for the player's JSON: an unknown path or a
// wrong method is 404 {"error":"not_found"}, never the storefront's HTML
// page or a 405. The routes exist only with viewer accounts and playback.
func mountWatch(r chi.Router, viewerAccounts bool, play *playbackweb.Web, requireViewer func(http.Handler) http.Handler) {
	r.Route("/watch", func(r chi.Router) {
		r.NotFound(playbackweb.NotFoundJSON.ServeHTTP)
		r.MethodNotAllowed(playbackweb.NotFoundJSON.ServeHTTP)
		if viewerAccounts && play != nil {
			r.Group(func(r chi.Router) {
				r.Use(requireViewer)
				play.ViewerRoutes(r)
			})
		}
	})
}
