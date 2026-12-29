package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/migrations"
)

var encodeRes = app.EncodeResult{
	Probe: domain.Probe{DurationMS: 7_293_000, Width: 1920, Height: 800, HasAudio: true},
	Renditions: []domain.Rendition{
		{Name: "1080", Width: 1920, Height: 800, BitrateK: 5000},
		{Name: "360", Width: 640, Height: 266, BitrateK: 600},
	},
}

func stateOf(t *testing.T, pool *pgxpool.Pool, assetID string) domain.AssetState {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT state FROM assets WHERE id = $1`, assetID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return domain.AssetState(s)
}

// readyEvents are the payloads of the stored AssetReady events.
func readyEvents(t *testing.T, pool *pgxpool.Pool) []map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT payload FROM domain_events WHERE type = $1 ORDER BY occurred_at, id`, postgres.EventAssetReady)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// toReady claims the oldest queued job and takes it to ready.
// readyIn reserves the job's stream directory and marks it ready there.
func readyIn(ctx context.Context, js *postgres.Jobs, jobID, token string, rev int) (app.ReadyResult, error) {
	dir, _, err := js.ReserveStreamDir(ctx, jobID, token)
	if err != nil {
		return app.ReadyResult{}, err
	}
	return js.Ready(ctx, jobID, token, rev, dir)
}

func reserve(t *testing.T, js *postgres.Jobs, c *app.Claimed) string {
	t.Helper()
	dir, _, err := js.ReserveStreamDir(context.Background(), c.Job.ID, c.Token)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func toReady(t *testing.T, js *postgres.Jobs) *app.Claimed {
	t.Helper()
	ctx := context.Background()
	c := claim(t, js)
	if sup, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil || sup {
		t.Fatalf("MarkEncoded = %v, %v", sup, err)
	}
	if res, err := readyIn(ctx, js, c.Job.ID, c.Token, 0); err != nil || res.Superseded {
		t.Fatalf("Ready = %+v, %v", res, err)
	}
	return c
}

func TestJobs_MarkEncodedKeepsJobRunning(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	ctx := context.Background()
	sup, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes)
	if err != nil || sup {
		t.Fatalf("MarkEncoded = %v, %v", sup, err)
	}
	cur, _ := r.Current(ctx, a.TitleID)
	if cur.State != domain.StateEncoded || cur.DurationMS != 7_293_000 || cur.Width != 1920 || !cur.HasAudio {
		t.Fatalf("asset = %+v", cur)
	}
	rs, err := r.Renditions(ctx, a.ID)
	if err != nil || len(rs) != 2 || rs[0] != encodeRes.Renditions[0] {
		t.Fatalf("Renditions = %+v, %v", rs, err)
	}
	if got := jobsOf(t, pool, a.ID); got[0].State != "running" || !got[0].HasLease {
		t.Fatalf("job = %+v", got)
	}
	if _, err := js.Renew(ctx, c.Job.ID, c.Token, 0.99, 0, lease); err != nil {
		t.Fatalf("Renew after MarkEncoded = %v", err)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingCompleted]; n != 0 {
		t.Fatalf("EncodingCompleted = %d before Ready", n)
	}
}

func TestJobs_MarkEncodedOnSupersededCancels(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	if _, _, err := r.Insert(ctx, asset(title, "up2", t0.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	sup, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes)
	if err != nil || !sup {
		t.Fatalf("MarkEncoded = %v, %v; want superseded", sup, err)
	}
	if got := jobsOf(t, pool, first.ID); got[0].State != "cancelled" || got[0].Code != domain.CodeCancelled {
		t.Fatalf("job = %+v", got)
	}
	if st := stateOf(t, pool, first.ID); st != domain.StateSuperseded {
		t.Fatalf("state = %s", st)
	}
}

func TestJobs_MarkEncodedAfterLossReturnsLeaseLost(t *testing.T) {
	r, js, pool := newJobs(t)
	uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if _, err := js.MarkEncoded(context.Background(), c.Job.ID, "00000000-0000-0000-0000-000000000000", encodeRes); !errors.Is(err, app.ErrLeaseLost) {
		t.Fatalf("MarkEncoded with a stale token = %v", err)
	}
}

func TestJobs_ReadyMarksReadyAndEmits(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	res, err := readyIn(ctx, js, c.Job.ID, c.Token, 0)
	if err != nil || res.Superseded || len(res.Replaced) != 0 {
		t.Fatalf("Ready = %+v, %v", res, err)
	}
	if st := stateOf(t, pool, a.ID); st != domain.StateReady {
		t.Fatalf("state = %s", st)
	}
	if got := jobsOf(t, pool, a.ID); got[0].State != "succeeded" || got[0].Progress != 1 || got[0].HasLease {
		t.Fatalf("job = %+v", got)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingCompleted]; n != 1 {
		t.Fatalf("EncodingCompleted = %d", n)
	}
	evs := readyEvents(t, pool)
	if len(evs) != 1 || evs[0]["asset_id"] != a.ID || evs[0]["title_id"] != a.TitleID {
		t.Fatalf("AssetReady = %v", evs)
	}
	if v, ok := evs[0]["replaced_asset_id"]; !ok || v != nil {
		t.Fatalf("replaced_asset_id = %v (present %v), want null", v, ok)
	}
}

func TestJobs_ReadyAfterLossReturnsLeaseLost(t *testing.T) {
	r, js, pool := newJobs(t)
	uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	ctx := context.Background()
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	expire(t, pool, c.Job.ID)
	if _, _, err := js.RequeueExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Ready(ctx, c.Job.ID, c.Token, 0, "stream-1"); !errors.Is(err, app.ErrLeaseLost) {
		t.Fatalf("Ready after the lease expired = %v", err)
	}
}

func TestJobs_ReadyReplacesPreviousReady(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	toReady(t, js)
	second := asset(title, "up2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, second); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	if c.Asset.ID != second.ID {
		t.Fatalf("claimed %s, want the second asset", c.Asset.ID)
	}
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, pool, first.ID); st != domain.StateReady {
		t.Fatalf("old asset while the new one packages = %s, want ready", st)
	}
	res, err := readyIn(ctx, js, c.Job.ID, c.Token, 0)
	if err != nil || res.Superseded {
		t.Fatalf("Ready = %+v, %v", res, err)
	}
	if len(res.Replaced) != 1 || res.Replaced[0].ID != first.ID || res.Replaced[0].State != domain.StateSuperseded {
		t.Fatalf("Replaced = %+v, want the old ready asset", res.Replaced)
	}
	if st := stateOf(t, pool, first.ID); st != domain.StateSuperseded {
		t.Fatalf("old asset = %s", st)
	}
	if st := stateOf(t, pool, second.ID); st != domain.StateReady {
		t.Fatalf("new asset = %s", st)
	}
	evs := readyEvents(t, pool)
	if len(evs) != 2 || evs[1]["asset_id"] != second.ID || evs[1]["replaced_asset_id"] != first.ID {
		t.Fatalf("AssetReady = %v", evs)
	}
}

func TestJobs_ReadyOnSupersededCancels(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	// A newer upload lands while the first one packages.
	if _, _, err := r.Insert(ctx, asset(title, "up2", t0.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	res, err := readyIn(ctx, js, c.Job.ID, c.Token, 0)
	if err != nil || !res.Superseded {
		t.Fatalf("Ready = %+v, %v; want superseded", res, err)
	}
	if got := jobsOf(t, pool, first.ID); got[0].State != "cancelled" || got[0].Code != domain.CodeCancelled {
		t.Fatalf("job = %+v", got)
	}
	if st := stateOf(t, pool, first.ID); st != domain.StateSuperseded {
		t.Fatalf("state = %s", st)
	}
	if n := len(readyEvents(t, pool)); n != 0 {
		t.Fatalf("AssetReady = %d", n)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingCompleted]; n != 0 {
		t.Fatalf("EncodingCompleted = %d", n)
	}
}

// Replaces PR 3's pin: a new upload keeps a ready recording (viewers go on
// watching it), but still replaces one that is only encoded.
func TestRepo_InsertOverReadyKeepsIt(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	toReady(t, js)
	_, old, err := r.Insert(ctx, asset(title, "up2", t0.Add(time.Minute)))
	if err != nil || len(old) != 0 {
		t.Fatalf("Insert over ready = %+v, %v; want nothing superseded", old, err)
	}
	if st := stateOf(t, pool, first.ID); st != domain.StateReady {
		t.Fatalf("ready asset = %s", st)
	}

	other := mustTitle(t, pool, "dziady")
	enc := asset(other, "up3", t0)
	if _, _, err := r.Insert(ctx, enc); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE assets SET state = 'encoded' WHERE id = $1`, enc.ID); err != nil {
		t.Fatal(err)
	}
	_, old, err = r.Insert(ctx, asset(other, "up4", t0.Add(time.Minute)))
	if err != nil || len(old) != 1 || old[0].ID != enc.ID || old[0].State != domain.StateSuperseded {
		t.Fatalf("Insert over encoded = %+v, %v; want it superseded", old, err)
	}
}

// Ready of one recording and an upload of a newer one race on the title.
// Either may win; neither may deadlock, and the newest is never lost.
func TestJobs_ReadyRacesInsert(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	for i := range 20 {
		title := mustTitle(t, pool, fmt.Sprintf("tytul-%d", i))
		first := asset(title, "a"+title, t0)
		if _, _, err := r.Insert(ctx, first); err != nil {
			t.Fatal(err)
		}
		c := claim(t, js)
		if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
			t.Fatal(err)
		}
		second := asset(title, "b"+title, t0.Add(time.Minute))
		var wg sync.WaitGroup
		var readyErr, insErr error
		wg.Add(2)
		dir := reserve(t, js, c)
		go func() { defer wg.Done(); _, readyErr = js.Ready(ctx, c.Job.ID, c.Token, 0, dir) }()
		go func() { defer wg.Done(); _, _, insErr = r.Insert(ctx, second) }()
		wg.Wait()
		if readyErr != nil || insErr != nil {
			t.Fatalf("rep %d: Ready = %v, Insert = %v", i, readyErr, insErr)
		}
		var ready int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM assets WHERE title_id = $1 AND state = 'ready'`, title).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready > 1 {
			t.Fatalf("rep %d: %d ready assets", i, ready)
		}
		if st := stateOf(t, pool, second.ID); st == domain.StateSuperseded {
			t.Fatalf("rep %d: the newest upload was superseded", i)
		}
		// Keep the next rep's claim on its own title.
		if _, err := pool.Exec(ctx, `UPDATE encoding_jobs SET state = 'cancelled' WHERE state = 'queued'`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepo_OneReadyPerTitle(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	a, b := asset(title, "up1", t0), asset(title, "up2", t0.Add(time.Minute))
	for _, x := range []domain.Asset{a, b} {
		if _, _, err := r.Insert(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE assets SET state = 'ready' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx, `UPDATE assets SET state = 'ready' WHERE id = $1`, b.ID)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" {
		t.Fatalf("second ready = %v, want a unique violation", err)
	}
}

func TestJobs_ClaimEncodedCarriesRenditions(t *testing.T) {
	r, js, pool := newJobs(t)
	uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if err := js.Release(ctx, c.Job.ID, c.Token); err != nil {
		t.Fatal(err)
	}
	again := claim(t, js)
	if again.Asset.State != domain.StateEncoded || len(again.Renditions) != 2 || again.Renditions[0] != encodeRes.Renditions[0] {
		t.Fatalf("Claim = %+v", again)
	}
	if again.Asset.DurationMS != 7_293_000 || !again.Asset.HasAudio {
		t.Fatalf("asset = %+v", again.Asset)
	}
}

func TestJobs_ClaimUploadedHasNoRenditions(t *testing.T) {
	r, js, pool := newJobs(t)
	uploaded(t, r, pool, "wesele")
	if c := claim(t, js); len(c.Renditions) != 0 {
		t.Fatalf("Renditions = %+v", c.Renditions)
	}
}

func TestRepo_RetryAllowedOnEncoded(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if err := js.Fail(ctx, c.Job.ID, c.Token, domain.CodePackaging, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := r.Retry(ctx, a.ID, ""); err != nil {
		t.Fatalf("Retry on encoded = %v", err)
	}
	if j, _ := r.LatestJob(ctx, a.ID); j == nil || j.State != domain.JobQueued {
		t.Fatalf("LatestJob = %+v", j)
	}
}

func TestRepo_RetryRefusedWhenReady(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if err := r.Retry(context.Background(), a.ID, ""); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("Retry on ready asset = %v", err)
	}
}

func TestRepo_Playing(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	if p, err := r.Playing(ctx, title); err != nil || p != nil {
		t.Fatalf("Playing with no asset = %+v, %v", p, err)
	}
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	if p, err := r.Playing(ctx, title); err != nil || p != nil {
		t.Fatalf("Playing before ready = %+v, %v", p, err)
	}
	toReady(t, js)
	if _, _, err := r.Insert(ctx, asset(title, "up2", t0.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	p, err := r.Playing(ctx, title)
	if err != nil || p == nil || p.ID != first.ID || p.State != domain.StateReady {
		t.Fatalf("Playing = %+v, %v; want the ready asset", p, err)
	}
	if p, err := r.Playing(ctx, "junk"); err != nil || p != nil {
		t.Fatalf("Playing(junk) = %+v, %v", p, err)
	}
}

// The originals sweep may delete an original once its asset is superseded.
func TestRepo_KnownKeysSkipsSuperseded(t *testing.T) {
	r, pool := newRepo(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	for i, up := range []string{"up1", "up2"} {
		if _, _, err := r.Insert(ctx, asset(title, up, t0.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.KnownKeys(ctx, []string{"originals/up1.mov", "originals/up2.mov"})
	if err != nil || got["originals/up1.mov"] || !got["originals/up2.mov"] {
		t.Fatalf("KnownKeys = %v, %v; want only the current asset's key", got, err)
	}
}

func TestMigration_BackfillQueuesEncodedAssets(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sqlDB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	ins := `INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id, created_at)
		VALUES ($1, $2, $3, 'originals/'||$4||'.mov', 'x.mov', 1, $4, $5)`
	idle, busy, sup, upl := "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002",
		"00000000-0000-0000-0000-000000000003", "00000000-0000-0000-0000-000000000004"
	t1, t2, t3 := mustTitle(t, pool, "wesele"), mustTitle(t, pool, "dziady"), mustTitle(t, pool, "kordian")
	exec(ins, sup, t1, "superseded", "u3", t0)
	exec(ins, idle, t1, "encoded", "u1", t0.Add(time.Minute))
	exec(ins, busy, t2, "encoded", "u2", t0)
	exec(`INSERT INTO encoding_jobs (id, asset_id, state) VALUES (gen_random_uuid(), $1, 'running')`, busy)
	exec(ins, upl, t3, "uploaded", "u4", t0)
	// the current recording is the newer upload: the older encoded one is not packaged
	t4 := mustTitle(t, pool, "balladyna")
	older, newer := "00000000-0000-0000-0000-000000000005", "00000000-0000-0000-0000-000000000006"
	exec(ins, older, t4, "encoded", "u5", t0)
	exec(ins, newer, t4, "uploaded", "u6", t0.Add(time.Minute))
	if _, err := p.UpTo(ctx, 7); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{idle: {"queued"}, busy: {"running"}, sup: nil, upl: nil, older: nil, newer: nil} {
		got := jobsOf(t, pool, id)
		if len(got) != len(want) {
			t.Errorf("asset %s: jobs %+v, want %v", id, got, want)
			continue
		}
		for i := range want {
			if got[i].State != want[i] {
				t.Errorf("asset %s: jobs %+v, want %v", id, got, want)
			}
		}
	}
	// Down turns ready back into encoded, and cancels the packaging jobs:
	// a PR 3 encoder would re-encode those recordings for hours.
	exec(`UPDATE assets SET state = 'ready' WHERE id = $1`, upl)
	if _, err := p.DownTo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := pool.QueryRow(ctx, `SELECT state FROM assets WHERE id = $1`, upl).Scan(&st); err != nil || st != "encoded" {
		t.Fatalf("after down: %q, %v", st, err)
	}
	for _, id := range []string{idle, busy} {
		if got := jobsOf(t, pool, id); got[len(got)-1].State != "cancelled" {
			t.Errorf("after down, asset %s: jobs %+v, want the packaging job cancelled", id, got)
		}
	}
	if _, err := p.UpTo(ctx, 7); err != nil {
		t.Fatal(err)
	}
}

// waitLockWaiters waits until n sessions wait for a lock.
func waitLockWaiters(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var got int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d sessions wait for a lock", n)
}

// Review Focus 1 in full: A is ready, B packages, C is uploaded while B
// becomes ready. A blocker holds the title's rows while both queue behind
// it, Ready first in even reps and Insert first in odd ones, so each
// outcome runs: B wins (A superseded) or C does (B cancelled, A still
// ready). Never a deadlock, never two ready, never C lost.
func TestJobs_ReadyRacesInsertOverOldReady(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	for i := range 10 {
		title := mustTitle(t, pool, fmt.Sprintf("stary-%d", i))
		a := asset(title, fmt.Sprintf("a%d", i), t0)
		if _, _, err := r.Insert(ctx, a); err != nil {
			t.Fatal(err)
		}
		toReady(t, js)
		b := asset(title, fmt.Sprintf("b%d", i), t0.Add(time.Minute))
		if _, _, err := r.Insert(ctx, b); err != nil {
			t.Fatal(err)
		}
		c := claim(t, js)
		if c.Asset.ID != b.ID {
			t.Fatalf("rep %d: claimed %s, want B", i, c.Asset.ID)
		}
		if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
			t.Fatal(err)
		}
		newest := asset(title, fmt.Sprintf("c%d", i), t0.Add(2*time.Minute))

		blocker, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := blocker.Exec(ctx, `SELECT id FROM titles WHERE id = $1 FOR UPDATE`, title); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var res app.ReadyResult
		var readyErr, insErr error
		dir := reserve(t, js, c)
		ready := func() { defer wg.Done(); res, readyErr = js.Ready(ctx, c.Job.ID, c.Token, 0, dir) }
		insert := func() { defer wg.Done(); _, _, insErr = r.Insert(ctx, newest) }
		first, second := ready, insert
		if i%2 == 1 {
			first, second = insert, ready
		}
		wg.Add(2)
		go first()
		waitLockWaiters(t, pool, 1)
		go second()
		waitLockWaiters(t, pool, 2)
		if err := blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if readyErr != nil || insErr != nil {
			t.Fatalf("rep %d: Ready = %v, Insert = %v", i, readyErr, insErr)
		}
		sa, sb, sc := stateOf(t, pool, a.ID), stateOf(t, pool, b.ID), stateOf(t, pool, newest.ID)
		readyWon := i%2 == 0
		switch {
		case readyWon && !res.Superseded && sb == domain.StateReady && sa == domain.StateSuperseded:
		case !readyWon && res.Superseded && sb == domain.StateSuperseded && sa == domain.StateReady:
			if got := jobsOf(t, pool, b.ID); got[len(got)-1].State != "cancelled" {
				t.Fatalf("rep %d: B's job = %+v", i, got)
			}
		default:
			t.Fatalf("rep %d (Ready first %v): A %s, B %s (superseded %v)", i, readyWon, sa, sb, res.Superseded)
		}
		if sc != domain.StateUploaded {
			t.Fatalf("rep %d: C = %s", i, sc)
		}
		if _, err := pool.Exec(ctx, `UPDATE encoding_jobs SET state = 'cancelled' WHERE state = 'queued'`); err != nil {
			t.Fatal(err)
		}
	}
}

// An old (PR 3) encoder that finished across migration 7 leaves an encoded
// asset whose job succeeded and nothing queued: Retry must package it.
func TestRepo_RetryAllowedOnEncodedAfterSucceededJob(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE encoding_jobs SET state = 'succeeded', progress = 1, finished_at = now(), lease_token = NULL, lease_until = NULL WHERE id = $1`, c.Job.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.Retry(ctx, a.ID, ""); err != nil {
		t.Fatalf("Retry on encoded with a succeeded job = %v", err)
	}
	if j, _ := r.LatestJob(ctx, a.ID); j == nil || j.State != domain.JobQueued {
		t.Fatalf("LatestJob = %+v", j)
	}
}

// Two first uploads of a title at once: the asset rows to lock do not
// exist yet, so the title row is the lock. The later one must supersede
// the earlier, or a later Ready of the earlier would supersede the newest.
func TestRepo_ConcurrentFirstUploadsSupersede(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	for i := range 5 {
		title := mustTitle(t, pool, fmt.Sprintf("pierwsze-%d", i))
		blocker, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := blocker.Exec(ctx, `SELECT id FROM titles WHERE id = $1 FOR UPDATE`, title); err != nil {
			t.Fatal(err)
		}
		x, y := asset(title, fmt.Sprintf("x%d", i), t0), asset(title, fmt.Sprintf("y%d", i), t0.Add(time.Minute))
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() { defer wg.Done(); _, _, errs[0] = r.Insert(ctx, x) }()
		waitLockWaiters(t, pool, 1)
		go func() { defer wg.Done(); _, _, errs[1] = r.Insert(ctx, y) }()
		waitLockWaiters(t, pool, 2)
		if err := blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("rep %d: Insert = %v", i, errs)
		}
		var live int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM assets WHERE title_id = $1 AND state <> 'superseded'`, title).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if live != 1 {
			t.Fatalf("rep %d: %d current assets, want 1", i, live)
		}
	}
}
