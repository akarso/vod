package app_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func (r *fakeRepo) SweepInfo(_ context.Context, ids []string, deleteAfter, orphanAge time.Duration) (map[string]app.AssetSweep, error) {
	r.sweepArgs = [2]time.Duration{deleteAfter, orphanAge}
	out := map[string]app.AssetSweep{}
	for _, id := range ids {
		if a, ok := r.sweep[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func (r *fakeRepo) DeleteStreamDirRow(_ context.Context, assetID, dir string) error {
	r.deletedRows = append(r.deletedRows, assetID+"/"+dir)
	return nil
}

func (r *fakeRepo) DeleteStreamDirRows(_ context.Context, assetID string) error {
	r.deletedRows = append(r.deletedRows, assetID+"/*")
	return nil
}

const (
	sweepA = "aaaaaaaa-0000-0000-0000-00000000000a"
	sweepB = "bbbbbbbb-0000-0000-0000-00000000000b"
	sweepC = "cccccccc-0000-0000-0000-00000000000c"
)

type sweepRig struct {
	dir  string
	repo *fakeRepo
	svc  *app.Service
	log  *bytes.Buffer
}

// newSweepRig: real files in a temp dir, the given assets in the fake repo.
func newSweepRig(t *testing.T, assets map[string]app.AssetSweep) *sweepRig {
	t.Helper()
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeRepo{sweep: assets}
	var log bytes.Buffer
	svc := app.NewService(repo, st, fakeTitles{"t1": true}, freeGB(1000), limits, time.Now).
		WithGrace(6*time.Hour, 10*time.Minute).WithLog(slog.New(slog.NewTextHandler(&log, nil)))
	return &sweepRig{dir: dir, repo: repo, svc: svc, log: &log}
}

// put writes encoded/<rel> with the given age.
func (r *sweepRig) put(t *testing.T, rel string, age time.Duration) {
	t.Helper()
	p := filepath.Join(r.dir, "encoded", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	for d := filepath.Dir(p); d != filepath.Join(r.dir, "encoded"); d = filepath.Dir(d) {
		_ = os.Chtimes(d, at, at)
	}
}

func (r *sweepRig) has(rel string) bool {
	_, err := os.Stat(filepath.Join(r.dir, "encoded", rel))
	return err == nil
}

func (r *sweepRig) run(t *testing.T) int {
	t.Helper()
	n, err := r.svc.SweepEncoded(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *sweepRig) expect(t *testing.T, kept, gone []string) {
	t.Helper()
	for _, p := range kept {
		if !r.has(p) {
			t.Errorf("%s deleted", p)
		}
	}
	for _, p := range gone {
		if r.has(p) {
			t.Errorf("%s kept", p)
		}
	}
}

func dirs(kv ...string) map[string]app.DirSweep {
	m := map[string]app.DirSweep{}
	for i := 0; i < len(kv); i += 2 {
		st, exp := strings.CutSuffix(kv[i+1], "!") // "retired!" = expired
		m[kv[i]] = app.DirSweep{State: st, Expired: exp}
	}
	return m
}

// Without WithGrace the sweep keeps a replaced stream 6 h + 10 min + 1 min.
func TestNewService_DefaultGrace(t *testing.T) {
	repo := &fakeRepo{}
	st := newStorage()
	st.encoded = map[string]time.Time{sweepA: time.Now()}
	if _, err := app.NewService(repo, st, fakeTitles{}, freeGB(1), limits, time.Now).SweepEncoded(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := 6*time.Hour + 11*time.Minute; repo.sweepArgs != [2]time.Duration{want, app.OrphanAge} {
		t.Fatalf("SweepInfo got %v, want deleteAfter %v and OrphanAge", repo.sweepArgs, want)
	}
}

// A recording packaged before PR 2: its stream with the migration's row
// stays; without a row and with no other current directory it stays too,
// and the sweep logs it (doctor names the fix).
func TestSweepEncoded_PR1LayoutSurvivesFirstSweep(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{
		sweepA: {State: domain.StateReady, Dirs: dirs("stream", "current")},
		sweepB: {State: domain.StateReady},
	})
	r.put(t, sweepA+"/stream/master.m3u8", 48*time.Hour)
	r.put(t, sweepB+"/stream/master.m3u8", 48*time.Hour)
	r.put(t, sweepB+"/v360.mp4", 48*time.Hour)
	if n := r.run(t); n != 0 {
		t.Fatalf("deleted %d", n)
	}
	r.expect(t, []string{sweepA + "/stream/master.m3u8", sweepB + "/stream/master.m3u8", sweepB + "/v360.mp4"}, nil)
	if !strings.Contains(r.log.String(), "media.stream_without_row") || !strings.Contains(r.log.String(), sweepB) {
		t.Fatalf("log = %s", r.log)
	}
}

// A rowless stream next to a current stream-1 (an old encoder after the
// migration) is no session's: it goes after OrphanAge.
func TestSweepEncoded_RowlessStreamWithOtherCurrent(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{sweepA: {State: domain.StateReady, Dirs: dirs("stream-1", "current")}})
	r.put(t, sweepA+"/stream/master.m3u8", time.Hour)
	r.put(t, sweepA+"/stream-1/master.m3u8", time.Hour)
	r.run(t)
	r.expect(t, []string{sweepA + "/stream/master.m3u8"}, nil)
	_ = os.Chtimes(filepath.Join(r.dir, "encoded", sweepA, "stream"), time.Now().Add(-25*time.Hour), time.Now().Add(-25*time.Hour))
	if n := r.run(t); n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	r.expect(t, []string{sweepA + "/stream-1/master.m3u8"}, []string{sweepA + "/stream"})
}

func TestSweepEncoded_SupersededExpiredOnly(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{
		sweepA: {State: domain.StateSuperseded, Dirs: dirs("stream-1", "current")},
		sweepB: {State: domain.StateSuperseded, Expired: true, Dirs: dirs("stream-1", "current", "stream", "retired")},
	})
	r.put(t, sweepA+"/stream-1/1.m4s", 48*time.Hour)
	r.put(t, sweepB+"/stream-1/1.m4s", time.Hour)
	r.put(t, sweepB+"/stream/1.m4s", time.Hour)
	if n := r.run(t); n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	r.expect(t, []string{sweepA + "/stream-1/1.m4s"}, []string{sweepB})
	if !slices.Equal(r.repo.deletedRows, []string{sweepB + "/*"}) {
		t.Fatalf("rows deleted = %v", r.repo.deletedRows)
	}
}

func TestSweepEncoded_RetiredPerOwnDeadline(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{
		sweepA: {State: domain.StateReady, Dirs: dirs("stream", "retired!", "stream-1", "retired", "stream-2", "retired!", "stream-3", "current", "stream-4", "retired!")},
	})
	for _, p := range []string{"stream/1.m4s", "stream-1/1.m4s", "stream-2/1.m4s", "stream-3/1.m4s", "v360.mp4", "thumb.jpg"} {
		r.put(t, sweepA+"/"+p, 48*time.Hour)
	}
	r.put(t, "_check/stream/check.m3u8", 48*time.Hour)
	if n := r.run(t); n != 2 {
		t.Fatalf("deleted %d, want 2", n)
	}
	r.expect(t, []string{sweepA + "/stream-1/1.m4s", sweepA + "/stream-3/1.m4s", sweepA + "/v360.mp4", sweepA + "/thumb.jpg", "_check/stream/check.m3u8"},
		[]string{sweepA + "/stream", sweepA + "/stream-2"})
	slices.Sort(r.repo.deletedRows)
	// stream-4's row has no directory: only the row goes
	if !slices.Equal(r.repo.deletedRows, []string{sweepA + "/stream", sweepA + "/stream-2", sweepA + "/stream-4"}) {
		t.Fatalf("rows deleted = %v", r.repo.deletedRows)
	}
}

func TestSweepEncoded_PendingDuringPublishKept(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{sweepA: {State: domain.StateReady, Dirs: dirs("stream-1", "current", "stream-2", "pending", "stream-3", "pending!")}})
	for _, p := range []string{"stream-1/1.m4s", "stream-2/1.m4s", "stream-3/1.m4s"} {
		r.put(t, sweepA+"/"+p, 48*time.Hour)
	}
	if n := r.run(t); n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	r.expect(t, []string{sweepA + "/stream-1/1.m4s", sweepA + "/stream-2/1.m4s"}, []string{sweepA + "/stream-3"})
	if !slices.Equal(r.repo.deletedRows, []string{sweepA + "/stream-3"}) {
		t.Fatalf("rows deleted = %v", r.repo.deletedRows)
	}
}

func TestSweepEncoded_OrphansAndStale(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{sweepA: {State: domain.StateReady, Dirs: dirs("stream-1", "current")}})
	for _, p := range []string{"stream-1/1.m4s", "stream-9/1.m4s", "stream.old-1/1.m4s"} {
		r.put(t, sweepA+"/"+p, time.Minute)
	}
	r.put(t, sweepB+"/v360.mp4", 25*time.Hour) // no asset row, old
	r.put(t, sweepC+"/v360.mp4", time.Hour)    // no asset row, fresh
	if n := r.run(t); n != 3 {
		t.Fatalf("deleted %d, want 3", n)
	}
	r.expect(t, []string{sweepA + "/stream-1/1.m4s", sweepC + "/v360.mp4"}, []string{sweepA + "/stream-9", sweepA + "/stream.old-1", sweepB})
	if len(r.repo.deletedRows) != 0 {
		t.Fatalf("rows deleted = %v", r.repo.deletedRows)
	}
}

func TestSweepEncoded_ContinuesPastErrors(t *testing.T) {
	r := newSweepRig(t, map[string]app.AssetSweep{
		sweepA: {State: domain.StateReady, Dirs: dirs("stream-1", "retired!", "stream-2", "current")},
		sweepB: {State: domain.StateReady, Dirs: dirs("stream-1", "retired!", "stream-2", "current")},
	})
	for _, id := range []string{sweepA, sweepB} {
		r.put(t, id+"/stream-1/sub/1.m4s", 48*time.Hour)
		r.put(t, id+"/stream-2/1.m4s", 48*time.Hour)
	}
	locked := filepath.Join(r.dir, "encoded", sweepA, "stream-1", "sub")
	if err := os.Chmod(locked, 0o500); err != nil { // its file cannot be unlinked
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o750) })
	n, err := r.svc.SweepEncoded(context.Background())
	if err == nil || n != 1 {
		t.Fatalf("SweepEncoded = %d, %v; want 1 and an error", n, err)
	}
	r.expect(t, []string{sweepA + "/stream-1/sub/1.m4s"}, []string{sweepB + "/stream-1"})
	if !slices.Equal(r.repo.deletedRows, []string{sweepB + "/stream-1"}) {
		t.Fatalf("rows deleted = %v (a directory that stays keeps its row)", r.repo.deletedRows)
	}
}
