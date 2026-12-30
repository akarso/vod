package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/platform/config"
)

// Doctor tells the operator how much space replaced streams hold for
// running sessions, and when the sweep frees it.
func TestHeldCheck(t *testing.T) {
	storage := t.TempDir()
	cfg := config.Config{StorageDir: storage, StreamTTL: 10 * time.Minute, StreamGrace: 6 * time.Hour}
	enc := filepath.Join(storage, "encoded", readyA)
	for f, n := range map[string]int{"stream-1/a.m4s": 3 << 20, "stream-2/b.m4s": 1 << 20} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(enc, f)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(enc, f), make([]byte, n), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	first := time.Date(2026, 12, 30, 14, 5, 0, 0, time.Local)
	last := time.Date(2026, 12, 30, 20, 40, 0, 0, time.Local)
	var asked time.Duration
	held := func(_ context.Context, d time.Duration) ([]mediaapp.HeldDir, error) {
		asked = d
		return []mediaapp.HeldDir{
			{AssetID: readyA, Dir: "stream-2", From: last},
			{AssetID: readyA, Dir: "stream-1", From: first},
			{AssetID: readyA, Dir: "stream-9", From: last.Add(time.Hour)}, // gone from disk
		}, nil
	}
	c := heldCheck(t.Context(), cfg, held)
	if asked != 6*time.Hour+11*time.Minute {
		t.Fatalf("deleteAfter = %v", asked)
	}
	want := "info: held for running sessions: 4 MB in 2 directories, freed from about 2026-12-30 14:05 to 2026-12-30 20:40"
	if c.Name != "stream_held" || !c.OK || c.Detail != want {
		t.Fatalf("check = %+v\nwant detail %q", c, want)
	}

	none := func(context.Context, time.Duration) ([]mediaapp.HeldDir, error) { return nil, nil }
	if c := heldCheck(t.Context(), cfg, none); !c.OK || c.Detail != "info: nothing held for running sessions" {
		t.Fatalf("nothing held: %+v", c)
	}
	fail := func(context.Context, time.Duration) ([]mediaapp.HeldDir, error) {
		return nil, errors.New("no database")
	}
	if c := heldCheck(t.Context(), cfg, fail); c.OK || !strings.Contains(c.Detail, "no database") {
		t.Fatalf("failure: %+v", c)
	}
}
