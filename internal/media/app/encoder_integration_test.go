package app_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	catalogpg "github.com/akarso/vod/internal/catalog/adapters/postgres"
	catalog "github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/media/adapters/ffmpeg"
	"github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
)

type integ struct {
	repo *postgres.Repo
	enc  *app.Encoder
	st   *files.Storage
	dir  string
	pool *pgxpool.Pool
}

func newInteg(t *testing.T) *integ {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not in PATH")
	}
	pool := testdb.New(t)
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("packager"); err != nil {
		t.Skip("packager not in PATH")
	}
	tools, err := ffmpeg.New("ffmpeg", "ffprobe", "packager")
	if err != nil {
		t.Fatal(err)
	}
	enc := app.NewEncoder(postgres.NewJobs(pool, bus, time.Now), tools, st, app.EncoderConfig{
		Owner: "it", Preset: "veryfast", AudioLang: "pol", Concurrency: 1,
		Poll: 50 * time.Millisecond, Renew: 100 * time.Millisecond, Lease: time.Minute,
	}, nil)
	return &integ{repo: postgres.NewRepo(pool, bus, time.Now), enc: enc, st: st, dir: dir, pool: pool}
}

// upload stores original (written by write) as a new title's recording.
func (it *integ) upload(t *testing.T, write func(path string)) domain.Asset {
	t.Helper()
	ctx := context.Background()
	bus, _ := eventbus.New(it.pool, time.Now)
	title, err := catalogpg.NewAdminRepo(it.pool, bus, time.Now).Create(ctx, catalog.TitleInput{
		Slug: "t-" + uuid.NewString()[:8], Year: 2020, DurationMin: 90,
		Texts: map[string]catalog.Translation{"pl": {Name: "Wesele", Synopsis: "Opis"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	up := uuid.NewString()
	a := domain.Asset{ID: uuid.NewString(), TitleID: title, State: domain.StateUploaded, OriginalKey: "originals/" + up + ".mp4",
		OriginalName: "x.mp4", SizeBytes: 1, UploadID: up, CreatedAt: time.Now()}
	write(filepath.Join(it.dir, a.OriginalKey))
	if _, _, err := it.repo.Insert(ctx, a); err != nil {
		t.Fatal(err)
	}
	return a
}

// currentDir is the asset's current stream directory, encoded/<id>/<dir>.
func (it *integ) currentDir(t *testing.T, assetID string) string {
	t.Helper()
	var dir string
	if err := it.pool.QueryRow(context.Background(),
		`SELECT dir FROM asset_stream_dirs WHERE asset_id = $1 AND state = 'current'`, assetID).Scan(&dir); err != nil {
		t.Fatalf("current dir of %s: %v", assetID, err)
	}
	return filepath.Join(it.dir, "encoded", assetID, dir)
}

func TestEncoderIntegration_EncodesUploadedAsset(t *testing.T) {
	it := newInteg(t)
	a := it.upload(t, func(p string) {
		out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi", "-i", "sine",
			"-t", "4", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", p).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	ctx := context.Background()
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	cur, err := it.repo.Current(ctx, a.TitleID)
	if err != nil || cur.State != domain.StateReady || cur.Width != 640 || cur.Height != 360 || !cur.HasAudio || cur.DurationMS < 3900 {
		t.Fatalf("asset = %+v, %v", cur, err)
	}
	rs, _ := it.repo.Renditions(ctx, a.ID)
	if len(rs) != 1 || rs[0] != (domain.Rendition{Name: "360", Width: 640, Height: 360, BitrateK: 600}) {
		t.Fatalf("renditions = %+v", rs)
	}
	j, _ := it.repo.LatestJob(ctx, a.ID)
	if j.State != domain.JobSucceeded || j.Progress != 1 {
		t.Fatalf("job = %+v", j)
	}
	for _, f := range []string{"v360.mp4", "audio.mp4", "thumb.jpg"} {
		if _, err := os.Stat(filepath.Join(it.dir, "encoded", a.ID, f)); err != nil {
			t.Error(err)
		}
	}
	stream := it.currentDir(t, a.ID)
	if filepath.Base(stream) != "stream-1" {
		t.Errorf("current dir = %s, want stream-1", stream)
	}
	for _, f := range []string{"master.m3u8", "manifest.mpd", "v360/init.mp4", "audio/1.m4s"} {
		if _, err := os.Stat(filepath.Join(stream, f)); err != nil {
			t.Error(err)
		}
	}
	var n int
	if err := it.pool.QueryRow(ctx, `SELECT count(*) FROM domain_events WHERE type = $1 AND payload->>'asset_id' = $2`,
		postgres.EventAssetReady, a.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("AssetReady events = %d, %v", n, err)
	}
	entries, err := os.ReadDir(filepath.Join(it.dir, "work"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("work/ = %v, %v", entries, err)
	}
}

// A second upload replaces the ready one once it is ready itself; the
// replaced one keeps only its stream.
func TestEncoderIntegration_SecondUploadReplacesReady(t *testing.T) {
	it := newInteg(t)
	src := func(p string) {
		out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-t", "2", "-c:v", "libx264", "-preset", "ultrafast", p).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	first := it.upload(t, src)
	ctx := context.Background()
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	second := domain.Asset{ID: uuid.NewString(), TitleID: first.TitleID, State: domain.StateUploaded, OriginalKey: "originals/" + uuid.NewString() + ".mp4",
		OriginalName: "y.mp4", SizeBytes: 1, UploadID: uuid.NewString(), CreatedAt: time.Now()}
	src(filepath.Join(it.dir, second.OriginalKey))
	if _, old, err := it.repo.Insert(ctx, second); err != nil || len(old) != 0 {
		t.Fatalf("Insert = %+v, %v", old, err)
	}
	if p, _ := it.repo.Playing(ctx, first.TitleID); p == nil || p.ID != first.ID {
		t.Fatalf("Playing while the second encodes = %+v", p)
	}
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	if p, _ := it.repo.Playing(ctx, first.TitleID); p == nil || p.ID != second.ID {
		t.Fatalf("Playing = %+v, want the second", p)
	}
	// the original and rungs go at once; the stream stays for running
	// sessions until the serve sweep's grace period ends
	for _, p := range []string{filepath.Join("encoded", first.ID, "v360.mp4"), first.OriginalKey} {
		if _, err := os.Stat(filepath.Join(it.dir, p)); !os.IsNotExist(err) {
			t.Errorf("%s of the replaced recording: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(it.dir, "encoded", first.ID, "stream-1", "master.m3u8")); err != nil {
		t.Errorf("the replaced recording's stream: %v", err)
	}
}

func TestEncoderIntegration_CorruptOriginalFails(t *testing.T) {
	it := newInteg(t)
	a := it.upload(t, func(p string) {
		if err := os.WriteFile(p, []byte("definitely not a video file"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	ctx := context.Background()
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	j, _ := it.repo.LatestJob(ctx, a.ID)
	if j.State != domain.JobFailed || j.ErrorCode != domain.CodeUnreadable {
		t.Fatalf("job = %+v", j)
	}
}

// Subtitles added to a ready recording are packaged into its stream by a
// repack, off by default.
func TestEncoderIntegration_Subtitles(t *testing.T) {
	it := newInteg(t)
	a := it.upload(t, func(p string) {
		out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi", "-i", "sine",
			"-t", "4", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", p).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	ctx := context.Background()
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	p, err := domain.ParseSubtitles([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nZażółć gęślą jaźń\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := it.repo.SetSubtitle(ctx, a.ID, "pl", p, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("repack Step = %v, %v", ok, err)
	}
	if j, _ := it.repo.LatestJob(ctx, a.ID); j.State != domain.JobSucceeded {
		t.Fatalf("repack job = %+v", j)
	}
	stream := it.currentDir(t, a.ID)
	master, err := os.ReadFile(filepath.Join(stream, "master.m3u8"))
	if err != nil || !strings.Contains(string(master), `TYPE=SUBTITLES,URI="text-pl/index.m3u8"`) || !strings.Contains(string(master), "DEFAULT=NO") {
		t.Fatalf("master = %s, %v", master, err)
	}
	seg, err := os.ReadFile(filepath.Join(stream, "text-pl", "1.vtt"))
	if err != nil || !strings.Contains(string(seg), "Zażółć gęślą jaźń") {
		t.Fatalf("text-pl/1.vtt = %q, %v", seg, err)
	}
}

// A re-encode is a new recording from a hard link of the same original:
// once it is ready it replaces the old one, whose key goes while the data
// stays under the new key.
func TestEncoderIntegration_Reencode(t *testing.T) {
	it := newInteg(t)
	a := it.upload(t, func(p string) {
		out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi", "-i", "sine",
			"-t", "3", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", p).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	ctx := context.Background()
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	p, _ := domain.ParseSubtitles([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nRaz\n"))
	if _, err := it.repo.SetSubtitle(ctx, a.ID, "pl", p, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := it.enc.Step(ctx); !ok || err != nil { // the repack
		t.Fatalf("repack Step = %v, %v", ok, err)
	}
	svc := app.NewService(it.repo, it.st, nil, nil, domain.Limits{}, time.Now)
	b, err := svc.Reencode(ctx, a.TitleID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("re-encode Step = %v, %v", ok, err)
	}
	if cur, _ := it.repo.Playing(ctx, a.TitleID); cur == nil || cur.ID != b.ID {
		t.Fatalf("playing = %+v, want the re-encode %s", cur, b.ID)
	}
	if _, err := os.Stat(filepath.Join(it.dir, a.OriginalKey)); !os.IsNotExist(err) {
		t.Fatalf("old key: %v, want deleted", err)
	}
	if st, err := os.Stat(filepath.Join(it.dir, b.OriginalKey)); err != nil || st.Size() == 0 {
		t.Fatalf("new key: %v", err)
	}
	if subs, _ := it.repo.Subtitles(ctx, b.ID); len(subs) != 1 {
		t.Fatalf("subtitles = %+v", subs)
	}
	if _, err := os.Stat(filepath.Join(it.currentDir(t, b.ID), "text-pl", "index.m3u8")); err != nil {
		t.Fatalf("re-encoded stream lacks subtitles: %v", err)
	}
}

func inodeOf(t *testing.T, p string) uint64 {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

// A repack that adds subtitles writes only what changed: every segment
// and rendition playlist of the new version is a hard link to the one
// viewers watch.
func TestEncoderIntegration_RepackAddsOnlySubtitleBytes(t *testing.T) {
	it := newInteg(t)
	a := it.upload(t, func(p string) {
		out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi", "-i", "sine",
			"-t", "8", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", p).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	ctx := context.Background()
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	first := it.currentDir(t, a.ID)
	p, err := domain.ParseSubtitles([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nRaz\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := it.repo.SetSubtitle(ctx, a.ID, "pl", p, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := it.enc.Step(ctx); !ok || err != nil {
		t.Fatalf("repack Step = %v, %v", ok, err)
	}
	second := it.currentDir(t, a.ID)
	if filepath.Base(first) != "stream-1" || filepath.Base(second) != "stream-2" {
		t.Fatalf("dirs %s then %s", first, second)
	}
	mayDiffer := map[string]bool{"master.m3u8": true, "manifest.mpd": true}
	linked := 0
	err = filepath.WalkDir(second, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(second, path)
		if strings.HasPrefix(rel, "text-pl"+string(filepath.Separator)) || mayDiffer[rel] || filepath.Base(rel) == "init.mp4" {
			return nil
		}
		old := filepath.Join(first, rel)
		if _, err := os.Lstat(old); err != nil {
			t.Errorf("%s: not in %s", rel, filepath.Base(first))
			return nil
		}
		if inodeOf(t, path) != inodeOf(t, old) {
			t.Errorf("%s: a copy, not a link to the watched version", rel)
		}
		linked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if linked == 0 {
		t.Fatal("nothing linked")
	}
}
