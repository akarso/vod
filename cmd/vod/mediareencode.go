package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	mediapg "github.com/akarso/vod/internal/media/adapters/postgres"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/eventbus"
)

const reencodeUsage = "usage: vod media:reencode <slug> | --all"

// runMediaReencode processes the watched recording of one title (or of
// every title) again from its original: a new recording that replaces the
// old one once it is ready.
func runMediaReencode(e env) error {
	if len(e.args) != 1 {
		return errors.New(reencodeUsage)
	}
	if e.cfg.StorageDir == "" {
		return errors.New("media:reencode needs storage_dir (VOD_STORAGE_DIR)")
	}
	st, err := mediafiles.NewStorage(e.cfg.StorageDir)
	if err != nil {
		return err
	}
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		return err
	}
	svc := mediaapp.NewService(mediapg.NewRepo(pool, bus, time.Now), st, mediapg.NewTitles(pool), nil, domain.Limits{}, time.Now)
	return reencode(e.ctx, svc, e.args, e.stdout)
}

type reencoder interface {
	TitleBySlug(ctx context.Context, slug string) (string, error)
	PlayingTitles(ctx context.Context) ([]mediaapp.TitleRef, error)
	Reencode(ctx context.Context, titleID string) (domain.Asset, error)
}

func reencode(ctx context.Context, svc reencoder, args []string, out io.Writer) error {
	if len(args) != 1 || (strings.HasPrefix(args[0], "-") && args[0] != "--all") {
		return errors.New(reencodeUsage)
	}
	var titles []mediaapp.TitleRef
	if args[0] == "--all" {
		var err error
		if titles, err = svc.PlayingTitles(ctx); err != nil {
			return err
		}
	} else {
		id, err := svc.TitleBySlug(ctx, args[0])
		if err != nil {
			return err
		}
		if id == "" {
			return fmt.Errorf("unknown title %q", args[0])
		}
		titles = []mediaapp.TitleRef{{ID: id, Slug: args[0]}}
	}
	failed := 0
	for _, t := range titles {
		a, err := svc.Reencode(ctx, t.ID)
		switch {
		case errors.Is(err, mediaapp.ErrBusy), errors.Is(err, mediaapp.ErrNothingPlaying):
			_, err = fmt.Fprintf(out, "skip %s: %s\n", t.Slug, strings.TrimPrefix(err.Error(), "media: "))
		case err != nil:
			failed++
			_, err = fmt.Fprintf(out, "error %s: %v\n", t.Slug, err)
		default:
			_, err = fmt.Fprintf(out, "reencode %s: queued %s\n", t.Slug, a.ID)
		}
		if err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d title(s) failed", failed)
	}
	return nil
}
