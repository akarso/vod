package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func (r *rig) hasDir(dir string) bool {
	_, err := os.Stat(filepath.Join(r.dir, "encoded", assetID, dir, "master.m3u8"))
	return err == nil
}

func TestEncoder_PublishesReservedDir(t *testing.T) {
	r := newRig(t, wide)
	r.store.reserve = "stream-4"
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v (last %+v)", got, r.store.last())
	}
	if r.store.readyDir != "stream-4" || !r.hasDir("stream-4") || r.hasDir(domain.LegacyStreamDir) {
		t.Fatalf("Ready got %q; stream-4 published %v, stream %v", r.store.readyDir, r.hasDir("stream-4"), r.hasDir(domain.LegacyStreamDir))
	}
	r.workEmpty(t)
}

// Comparing a long show's files takes minutes: the lease is renewed
// meanwhile and each compared block is progress for the stall watchdog.
func TestEncoder_LinksUnderLease(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Stall = 60 * time.Millisecond })
	r.asReady(t, wide, true)
	r.store.current = "stream-3"
	r.store.renewed = make(chan float64, 1000)
	renewsDuringLink := 0
	r.files.link = func(ctx context.Context, _, _, _ string, progress func()) (int64, error) {
		for len(r.store.renewed) > 0 {
			<-r.store.renewed
		}
		for range 15 {
			progress()
			time.Sleep(10 * time.Millisecond)
		}
		renewsDuringLink = len(r.store.renewed)
		return 1 << 20, ctx.Err()
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"ready"}) {
		t.Fatalf("calls = %v (last %+v)", got, r.store.last())
	}
	if !slices.Contains(r.files.ops(), "link:stream-3") || renewsDuringLink == 0 {
		t.Fatalf("files %v, renews while linking %d", r.files.ops(), renewsDuringLink)
	}
}

// A repack of a ready recording that a newer upload superseded removes
// only its own new directory: viewers still watch the old one.
func TestEncoder_SupersededReadyRepackKeepsWatchedStream(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, true)
	r.store.ready = app.ReadyResult{Superseded: true}
	r.step(t, context.Background())
	if got := r.files.ops(); !slices.Equal(got, []string{"delete_dir:" + reserved}) {
		t.Fatalf("files = %v, want only the new directory deleted", got)
	}
	if r.hasDir(reserved) || !r.hasEncodedFile("v360.mp4") {
		t.Fatalf("new dir kept %v, encoding kept %v", r.hasDir(reserved), r.hasEncodedFile("v360.mp4"))
	}
}

func TestEncoder_SupersededBeforeReadyDiscards(t *testing.T) {
	r := newRig(t, wide)
	r.store.ready = app.ReadyResult{Superseded: true}
	r.step(t, context.Background())
	if got := r.files.ops(); !slices.Equal(got, []string{"delete_encoded:" + assetID}) || r.encoded() {
		t.Fatalf("files = %v, encoded kept %v", got, r.encoded())
	}
}

func TestEncoder_DirGoneDeletesOwnDir(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, true)
	r.store.ready = app.ReadyResult{DirGone: true}
	r.step(t, context.Background())
	if got := r.files.ops(); !slices.Equal(got, []string{"delete_dir:" + reserved}) || r.hasDir(reserved) {
		t.Fatalf("files = %v, dir kept %v", got, r.hasDir(reserved))
	}
	if !r.hasEncodedFile("v360.mp4") {
		t.Fatal("encoding deleted")
	}
}

func TestEncoder_LeaseLostAtReadyDeletesOwnDir(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, true)
	r.store.readyErr = app.ErrLeaseLost
	r.step(t, context.Background())
	if got := r.files.ops(); !slices.Equal(got, []string{"delete_dir:" + reserved}) || r.hasDir(reserved) {
		t.Fatalf("files = %v, dir kept %v", got, r.hasDir(reserved))
	}
}

// Ready may have committed before the connection broke: the directory
// may be the current one, so it stays.
func TestEncoder_UnconfirmedReadyKeepsDir(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, true)
	r.store.readyErr = errors.New("connection reset by peer")
	r.step(t, context.Background())
	if got := r.files.ops(); len(got) != 0 || !r.hasDir(reserved) {
		t.Fatalf("files = %v, dir kept %v", got, r.hasDir(reserved))
	}
}

// The recording viewers watched keeps its stream directories for running
// sessions (the serve sweep removes them after the grace period); its
// original and rungs go at once. A replaced one never ready goes whole.
func TestEncoder_ReplacedKeepsStreamDirsOnly(t *testing.T) {
	r := newRig(t, wide)
	const prev, never = "55555555-5555-5555-5555-555555555555", "66666666-6666-6666-6666-666666666666"
	for _, p := range []string{"encoded/" + prev + "/v360.mp4", "encoded/" + prev + "/stream-1/master.m3u8", "encoded/" + never + "/v360.mp4",
		"originals/prev.mov", "originals/never.mov"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(r.dir, p)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.dir, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.store.ready = app.ReadyResult{PrevReady: prev, Replaced: []domain.Asset{
		{ID: prev, OriginalKey: "originals/prev.mov", State: domain.StateSuperseded},
		{ID: never, OriginalKey: "originals/never.mov", State: domain.StateSuperseded},
	}}
	r.step(t, context.Background())
	if got := r.files.ops(); !slices.Equal(got, []string{"delete_renditions:" + prev, "delete_encoded:" + never}) {
		t.Fatalf("files = %v", got)
	}
	for p, kept := range map[string]bool{"encoded/" + prev + "/stream-1/master.m3u8": true, "encoded/" + prev + "/v360.mp4": false,
		"encoded/" + never: false, "originals/prev.mov": false, "originals/never.mov": false} {
		if _, err := os.Stat(filepath.Join(r.dir, p)); (err == nil) != kept {
			t.Errorf("%s: kept %v, want %v", p, err == nil, kept)
		}
	}
}
