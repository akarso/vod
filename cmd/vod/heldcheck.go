package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/doctor"
)

// heldCheck (informational): the space replaced streams hold for running
// sessions, and when the sweep in serve frees it.
func heldCheck(ctx context.Context, cfg config.Config, held func(context.Context, time.Duration) ([]mediaapp.HeldDir, error)) doctor.Check {
	const name = "stream_held"
	dirs, err := held(ctx, mediaapp.DeleteAfter(cfg.StreamGrace, cfg.StreamTTL))
	if err != nil {
		return doctor.Check{Name: name, Detail: "cannot list held stream directories: " + err.Error()}
	}
	var paths []string
	var first, last time.Time
	for _, d := range dirs {
		p := filepath.Join(cfg.StorageDir, mediafiles.EncodedDir, d.AssetID, d.Dir)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		paths = append(paths, p)
		if first.IsZero() || d.From.Before(first) {
			first = d.From
		}
		if d.From.After(last) {
			last = d.From
		}
	}
	if len(paths) == 0 {
		return doctor.Check{Name: name, OK: true, Detail: "info: nothing held for running sessions"}
	}
	n, err := mediafiles.HeldBytes(paths)
	if err != nil {
		return doctor.Check{Name: name, Detail: "cannot measure held stream directories: " + err.Error()}
	}
	const at = "2006-01-02 15:04"
	return doctor.Check{Name: name, OK: true, Detail: fmt.Sprintf("info: held for running sessions: %s in %d directories, freed from about %s to %s",
		humanSize(n, "en"), len(paths), first.Local().Format(at), last.Local().Format(at))}
}
