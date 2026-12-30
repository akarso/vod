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
