package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/migrations"
)

func parsed(t *testing.T, body string) domain.ParsedSubtitles {
	t.Helper()
	p, err := domain.ParseSubtitles([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const vtt2 = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nRaz\n\n00:00:03.000 --> 00:00:04.000\nDwa\n"
const vtt1 = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nJeden\n"

func rev(t *testing.T, pool *pgxpool.Pool, assetID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT subtitles_rev FROM assets WHERE id = $1`, assetID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// kinds are the asset's jobs as "state/kind", oldest first.
func kinds(t *testing.T, pool *pgxpool.Pool, assetID string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT state || '/' || kind FROM encoding_jobs WHERE asset_id = $1 ORDER BY created_at, id`, assetID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRepo_SetSubtitleOnReadyQueuesRepack(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "queued/repack"}) {
		t.Errorf("jobs = %v", got)
	}
	if rev(t, pool, a.ID) != 1 {
		t.Errorf("rev = %d, want 1", rev(t, pool, a.ID))
	}
	infos, err := r.Subtitles(ctx, a.ID)
	if err != nil || len(infos) != 1 || infos[0].Lang != "pl" || infos[0].Cues != 2 || infos[0].UpdatedAt.IsZero() {
		t.Fatalf("Subtitles = %+v, %v", infos, err)
	}
}

// live: the change left a repack of the ready recording queued.
func TestRepo_SubtitleChangeLive(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	if live, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil || live {
		t.Fatalf("processing recording: live = %v, %v", live, err)
	}
	toReady(t, js)
	if live, err := r.SetSubtitle(ctx, a.ID, "en", parsed(t, vtt2), ""); err != nil || !live {
		t.Fatalf("ready recording: live = %v, %v", live, err)
	}
	// the repack queued above reads this change too
	if live, err := r.DeleteSubtitle(ctx, a.ID, "pl"); err != nil || !live {
		t.Fatalf("delete with a repack queued: live = %v, %v", live, err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "queued/repack"}) {
		t.Errorf("jobs = %v", got)
	}
}

func TestDeleteMissingSubtitles_NotLive(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if live, err := r.DeleteSubtitle(context.Background(), a.ID, "en"); err != nil || live {
		t.Fatalf("live = %v, %v", live, err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode"}) {
		t.Errorf("jobs = %v", got)
	}
}

func TestRepo_SetSubtitleWithActiveJobQueuesNothing(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	claim(t, js)
	if _, err := r.SetSubtitle(context.Background(), a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"running/encode"}) {
		t.Errorf("jobs = %v", got)
	}
	if rev(t, pool, a.ID) != 1 {
		t.Errorf("rev = %d", rev(t, pool, a.ID))
	}
}

func TestRepo_SetSubtitleOnUploadedQueuesNothing(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if err := js.Fail(context.Background(), c.Job.ID, c.Token, domain.CodeFFmpeg, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(context.Background(), a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"failed/encode"}) {
		t.Errorf("jobs = %v", got)
	}
}

func TestRepo_SubtitleOnSupersededRefused(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	b := asset(a.TitleID, "up-2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("SetSubtitle on superseded = %v", err)
	}
	if _, err := r.SetSubtitle(ctx, "00000000-0000-0000-0000-00000000dead", "pl", parsed(t, vtt2), ""); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("SetSubtitle on unknown = %v", err)
	}
	if infos, _ := r.Subtitles(ctx, a.ID); len(infos) != 0 {
		t.Errorf("stored: %+v", infos)
	}
}

func TestRepo_ReplaceAndDeleteSubtitle(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	for _, b := range []string{vtt2, vtt1} {
		if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, b), ""); err != nil {
			t.Fatal(err)
		}
	}
	if infos, _ := r.Subtitles(ctx, a.ID); len(infos) != 1 || infos[0].Cues != 1 {
		t.Fatalf("after replace: %+v", infos)
	}
	if rev(t, pool, a.ID) != 2 {
		t.Errorf("rev = %d, want 2", rev(t, pool, a.ID))
	}
	for range 2 {
		if _, err := r.DeleteSubtitle(ctx, a.ID, "pl"); err != nil {
			t.Fatal(err)
		}
	}
	if infos, _ := r.Subtitles(ctx, a.ID); len(infos) != 0 {
		t.Errorf("after delete: %+v", infos)
	}
	if rev(t, pool, a.ID) != 3 {
		t.Errorf("rev = %d, want 3 (a second delete changes nothing)", rev(t, pool, a.ID))
	}
}

func TestRepo_CopySubtitlesFromOlder(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	for _, l := range []string{"pl", "en"} {
		if _, err := r.SetSubtitle(ctx, a.ID, l, parsed(t, vtt2), ""); err != nil {
			t.Fatal(err)
		}
	}
	b := asset(a.TitleID, "up-2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, b); err != nil {
		t.Fatal(err)
	}
	if has, err := r.HasOlderSubtitles(ctx, b.ID); err != nil || !has {
		t.Fatalf("HasOlderSubtitles(new) = %v, %v", has, err)
	}
	if has, err := r.HasOlderSubtitles(ctx, a.ID); err != nil || has {
		t.Fatalf("HasOlderSubtitles(oldest) = %v, %v", has, err)
	}
	n, _, err := r.CopySubtitles(ctx, b.ID, "")
	if err != nil || n != 2 {
		t.Fatalf("CopySubtitles = %d, %v", n, err)
	}
	var same int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM asset_subtitles s JOIN asset_subtitles o ON o.lang = s.lang AND o.body = s.body
		WHERE s.asset_id = $1 AND o.asset_id = $2`, b.ID, a.ID).Scan(&same); err != nil || same != 2 {
		t.Fatalf("copied bodies equal: %d, %v", same, err)
	}
	if rev(t, pool, b.ID) != 1 {
		t.Errorf("rev = %d, want 1", rev(t, pool, b.ID))
	}
	lone := uploaded(t, r, pool, "dziady")
	if n, _, err := r.CopySubtitles(ctx, lone.ID, ""); err != nil || n != 0 {
		t.Errorf("copy without an older recording = %d, %v; want 0", n, err)
	}
	if rev(t, pool, lone.ID) != 0 {
		t.Errorf("nothing copied, yet rev = %d", rev(t, pool, lone.ID))
	}
}

func TestJobs_ClaimPrefersRepack(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	enc := uploaded(t, r, pool, "dziady") // queued encode, older than the repack below
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	if c := claim(t, js); c.Asset.ID != a.ID {
		t.Fatalf("claimed %s (the encode of %s), want the repack of %s", c.Asset.ID, enc.ID, a.ID)
	}
}

func TestMigration_SubtitlesDown(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	r, js, _ := newJobsOn(t, pool)
	a := uploaded(t, r, pool, "wesele")
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "en", parsed(t, vtt2), ""); err != nil { // queues a repack
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if got := jobsOf(t, pool, a.ID); got[len(got)-1].State != "cancelled" {
		t.Errorf("after down: jobs %+v, want the repack cancelled", got)
	}
	if _, err := p.UpTo(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if rev(t, pool, a.ID) != 0 {
		t.Errorf("rev after down/up = %d", rev(t, pool, a.ID))
	}
}
