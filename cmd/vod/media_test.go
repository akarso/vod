package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	catalogadmin "github.com/akarso/vod/internal/catalog/adapters/adminweb"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/config"
)

func TestHumanSize(t *testing.T) {
	for _, c := range []struct {
		b      int64
		locale string
		want   string
	}{
		{4831838208, "pl", "4,5 GB"},
		{4831838208, "en", "4.5 GB"},
		{200 << 30, "pl", "200 GB"},
		{734003200, "pl", "700 MB"},
		{1536 << 10, "pl", "1,5 MB"},
	} {
		if got := humanSize(c.b, c.locale); got != c.want {
			t.Errorf("humanSize(%d, %s) = %q, want %q", c.b, c.locale, got, c.want)
		}
	}
}

func TestMediaStorageDir_NotUnderMediaDir(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "media", "rec"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "media", "rec"), filepath.Join(base, "link-into-media")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		media, storage string
		ok             bool
	}{
		{filepath.Join(base, "media"), filepath.Join(base, "storage"), true},
		{filepath.Join(base, "media"), filepath.Join(base, "media", "storage"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "media"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "media-storage"), true},
		{"", filepath.Join(base, "storage"), true},
		{filepath.Join(base, "media"), filepath.Join(base, "media", "..recordings"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "link-into-media"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "not-yet", "storage"), true},
	} {
		err := checkStorageDir(config.Config{MediaDir: c.media, StorageDir: c.storage})
		if (err == nil) != c.ok {
			t.Errorf("media %q storage %q: err = %v", c.media, c.storage, err)
		}
		if err != nil && !strings.Contains(err.Error(), "media_dir") {
			t.Errorf("error does not name media_dir: %v", err)
		}
	}
}

// The free space serve reports to new uploads leaves out what uploads in progress will still write.
func TestFreeForUploads_SubtractsPending(t *testing.T) {
	dir := t.TempDir()
	uploads := filepath.Join(dir, "uploads")
	if err := os.MkdirAll(uploads, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := freeForUploads(dir)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uploads, "x.info"), []byte(`{"ID":"x","Size":1099511627776}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uploads, "x"), nil, 0o644); err != nil { // tusd creates it empty
		t.Fatal(err)
	}
	after, err := freeForUploads(dir)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d := before - after; d < 1<<40-1<<30 || d > 1<<40+1<<30 {
		t.Fatalf("free went from %d to %d; want about 1 TiB less", before, after)
	}
}

func TestFillSubtitles(t *testing.T) {
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.Local)
	ready := &domain.Asset{ID: "a0", State: domain.StateReady}
	newer := &domain.Asset{ID: "a1", State: domain.StateUploaded}
	rs := mediaapp.RecordingStatus{Asset: newer, Playing: ready, CanCopy: true,
		PlayingSubtitles: []domain.SubtitleInfo{{Lang: "pl", Cues: 12, UpdatedAt: at}}}
	var vm catalogadmin.RecordingVM
	fillSubtitles(&vm, rs, []string{"pl"})
	if len(vm.SubtitleLangs) != 1 || vm.SubtitleLangs[0] != "pl" {
		t.Errorf("langs = %v", vm.SubtitleLangs)
	}
	if len(vm.Subtitles) != 2 {
		t.Fatalf("blocks = %+v", vm.Subtitles)
	}
	cur, play := vm.Subtitles[0], vm.Subtitles[1]
	if cur.AssetID != "a1" || cur.Playing || !cur.CanCopy || len(cur.List) != 0 {
		t.Errorf("current block = %+v", cur)
	}
	if play.AssetID != "a0" || !play.Playing || play.CanCopy || len(play.List) != 1 || play.List[0] != (catalogadmin.SubtitleVM{Lang: "pl", Cues: 12, UpdatedAt: "2026-12-28 10:00"}) {
		t.Errorf("playing block = %+v", play)
	}
	if vm.WarnNoSubtitles != "pending" {
		t.Errorf("warning = %q", vm.WarnNoSubtitles)
	}
	vm = catalogadmin.RecordingVM{}
	fillSubtitles(&vm, mediaapp.RecordingStatus{Asset: ready, Playing: ready}, nil)
	if len(vm.Subtitles) != 1 || vm.Subtitles[0].Playing {
		t.Errorf("one recording: %+v", vm.Subtitles)
	}
}

func TestUnsupportedSubtitleLangs(t *testing.T) {
	if got := unsupportedSubtitleLangs([]string{"pl", "uk", "en", "de"}); len(got) != 2 || got[0] != "uk" || got[1] != "de" {
		t.Errorf("got %v", got)
	}
	if got := unsupportedSubtitleLangs([]string{"pl", "en"}); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

// The panel marks the newer recording's copies of the watched one's
// subtitles, and tells on the watched block that changes go to them too.
func TestFillSubtitles_Copies(t *testing.T) {
	ready := &domain.Asset{ID: "a0", State: domain.StateReady}
	newer := &domain.Asset{ID: "a1", State: domain.StateUploaded}
	rs := mediaapp.RecordingStatus{Asset: newer, Playing: ready,
		Subtitles:        []domain.SubtitleInfo{{Lang: "en"}, {Lang: "pl", CopiedFrom: "a0"}},
		PlayingSubtitles: []domain.SubtitleInfo{{Lang: "pl"}}}
	var vm catalogadmin.RecordingVM
	fillSubtitles(&vm, rs, nil)
	cur, play := vm.Subtitles[0], vm.Subtitles[1]
	if cur.List[0].FromPlaying || !cur.List[1].FromPlaying || cur.ReachesNewer {
		t.Errorf("current block = %+v", cur)
	}
	if !play.ReachesNewer {
		t.Errorf("playing block = %+v", play)
	}
	vm = catalogadmin.RecordingVM{}
	rs.Subtitles = []domain.SubtitleInfo{{Lang: "pl"}}
	fillSubtitles(&vm, rs, nil)
	if vm.Subtitles[1].ReachesNewer {
		t.Errorf("no copies: %+v", vm.Subtitles[1])
	}
}

func TestFillSubtitles_Behind(t *testing.T) {
	ready := &domain.Asset{ID: "a0", State: domain.StateReady}
	newer := &domain.Asset{ID: "a1", State: domain.StateUploaded}
	rs := mediaapp.RecordingStatus{Asset: newer, Playing: ready,
		Subtitles:        []domain.SubtitleInfo{{Lang: "pl", CopiedFrom: "a0", Behind: true}},
		PlayingSubtitles: []domain.SubtitleInfo{{Lang: "pl"}}}
	var vm catalogadmin.RecordingVM
	fillSubtitles(&vm, rs, nil)
	if row := vm.Subtitles[0].List[0]; !row.Behind || !row.FromPlaying {
		t.Errorf("row = %+v", row)
	}
	// once it is the watched one, "the watched recording" means itself: no note
	vm = catalogadmin.RecordingVM{}
	fillSubtitles(&vm, mediaapp.RecordingStatus{Asset: ready, Playing: ready, Subtitles: rs.Subtitles}, nil)
	if row := vm.Subtitles[0].List[0]; row.Behind {
		t.Errorf("after takeover: row = %+v", row)
	}
}
