package app_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
	if err != nil || cur.State != domain.StateEncoded || cur.Width != 640 || cur.Height != 360 || !cur.HasAudio || cur.DurationMS < 3900 {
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
