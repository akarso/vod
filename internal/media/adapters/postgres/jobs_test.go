package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
	"github.com/akarso/vod/migrations"
)

const lease = time.Minute

func newJobs(t *testing.T) (*postgres.Repo, *postgres.Jobs, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewRepo(pool, bus, time.Now), postgres.NewJobs(pool, bus, time.Now), pool
}

// uploaded inserts an asset for a new title and returns it.
func uploaded(t *testing.T, r *postgres.Repo, pool *pgxpool.Pool, slug string) domain.Asset {
	t.Helper()
	a := asset(mustTitle(t, pool, slug), "up-"+slug, t0)
	if _, _, err := r.Insert(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

type jobRow struct {
	State, Code     string
	Cancel          bool
	Interruptions   int
	Progress        float64
	HasLease        bool
	CreatedByAuthor bool
}

func jobsOf(t *testing.T, pool *pgxpool.Pool, assetID string) []jobRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT j.state, coalesce(j.error_code, ''), j.cancel_requested, j.interruptions, j.progress,
		       j.lease_token IS NOT NULL, j.created_by IS NOT DISTINCT FROM a.uploaded_by
		FROM encoding_jobs j JOIN assets a ON a.id = j.asset_id
		WHERE j.asset_id = $1 ORDER BY j.created_at, j.id`, assetID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []jobRow
	for rows.Next() {
		var j jobRow
		var p float32
		if err := rows.Scan(&j.State, &j.Code, &j.Cancel, &j.Interruptions, &p, &j.HasLease, &j.CreatedByAuthor); err != nil {
			t.Fatal(err)
		}
		j.Progress = float64(p)
		out = append(out, j)
	}
	return out
}

func eventTypes(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT type FROM domain_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out[s]++
	}
	return out
}

func expire(t *testing.T, pool *pgxpool.Pool, jobID string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE encoding_jobs SET lease_until = now() - interval '1 second' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}
}

func claim(t *testing.T, j *postgres.Jobs) *app.Claimed {
	t.Helper()
	c, err := j.Claim(context.Background(), "enc-1", lease)
	if err != nil || c == nil {
		t.Fatalf("Claim = %v, %v", c, err)
	}
	return c
}

func TestRepo_InsertQueuesJob(t *testing.T) {
	r, _, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	got := jobsOf(t, pool, a.ID)
	if len(got) != 1 || got[0].State != "queued" || !got[0].CreatedByAuthor {
		t.Fatalf("jobs = %+v", got)
	}
	j, err := r.LatestJob(context.Background(), a.ID)
	if err != nil || j == nil || j.State != domain.JobQueued || j.AssetID != a.ID {
		t.Fatalf("LatestJob = %+v, %v", j, err)
	}
}

// Pins today's rule (S4 PR3): a new upload replaces an encoded recording
// at once, and Finish deletes its encoding. PR4 keeps a ready recording
// until the new one is ready: this test changes with it.
func TestRepo_InsertSupersedesEncodedAsset(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE assets SET state = 'encoded' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	_, old, err := r.Insert(ctx, asset(title, "up2", t0.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 1 || old[0].ID != first.ID || old[0].State != domain.StateSuperseded {
		t.Fatalf("superseded = %+v, want the encoded asset", old)
	}
}

func TestRepo_InsertCancelsActiveJobs(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	first := asset(title, "up1", t0)
	if _, _, err := r.Insert(ctx, first); err != nil {
		t.Fatal(err)
	}
	claim(t, js) // first's job runs
	second := asset(title, "up2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, second); err != nil {
		t.Fatal(err)
	}
	if got := jobsOf(t, pool, first.ID); got[0].State != "running" || !got[0].Cancel {
		t.Fatalf("running job of superseded asset = %+v, want cancel requested", got)
	}
	third := asset(title, "up3", t0.Add(2*time.Minute))
	if _, _, err := r.Insert(ctx, third); err != nil {
		t.Fatal(err)
	}
	if got := jobsOf(t, pool, second.ID); got[0].State != "cancelled" || got[0].Code != domain.CodeCancelled {
		t.Fatalf("queued job of superseded asset = %+v, want cancelled", got)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingFailed]; n != 1 {
		t.Fatalf("EncodingFailed events = %d, want 1", n)
	}
}

func TestJobs_ClaimSkipLocked(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	var wg sync.WaitGroup
	got := make([]*app.Claimed, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = js.Claim(context.Background(), "enc", lease)
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if (got[0] == nil) == (got[1] == nil) {
		t.Fatalf("claims = %v, %v: want exactly one", got[0], got[1])
	}
	c := got[0]
	if c == nil {
		c = got[1]
	}
	if c.Asset.ID != a.ID || c.Job.State != domain.JobRunning || c.Token == "" || c.Asset.OriginalKey != a.OriginalKey {
		t.Fatalf("claimed = %+v", c)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingStarted]; n != 1 {
		t.Fatalf("EncodingStarted = %d", n)
	}
	if c2, err := js.Claim(context.Background(), "enc", lease); err != nil || c2 != nil {
		t.Fatalf("second Claim = %v, %v; want empty queue", c2, err)
	}
}

func TestJobs_RenewAfterLossReturnsLeaseLost(t *testing.T) {
	r, js, pool := newJobs(t)
	uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	expire(t, pool, c.Job.ID)
	if n, f, err := js.RequeueExpired(context.Background()); err != nil || n != 1 || f != 0 {
		t.Fatalf("RequeueExpired = %d, %d, %v", n, f, err)
	}
	if _, err := js.Renew(context.Background(), c.Job.ID, c.Token, 0.5, 10, lease); !errors.Is(err, app.ErrLeaseLost) {
		t.Fatalf("Renew = %v, want ErrLeaseLost", err)
	}
	for name, err := range map[string]error{
		"Fail":    js.Fail(context.Background(), c.Job.ID, c.Token, domain.CodeFFmpeg, "x"),
		"Cancel":  js.Cancel(context.Background(), c.Job.ID, c.Token),
		"Release": js.Release(context.Background(), c.Job.ID, c.Token),
	} {
		if !errors.Is(err, app.ErrLeaseLost) {
			t.Errorf("%s = %v, want ErrLeaseLost", name, err)
		}
	}
	if _, err := js.Succeed(context.Background(), c.Job.ID, c.Token, app.EncodeResult{}); !errors.Is(err, app.ErrLeaseLost) {
		t.Errorf("Succeed = %v, want ErrLeaseLost", err)
	}
}

func TestJobs_RenewReportsCancel(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	ctx := context.Background()
	if cancel, err := js.Renew(ctx, c.Job.ID, c.Token, 0.25, 600, lease); err != nil || cancel {
		t.Fatalf("Renew = %v, %v", cancel, err)
	}
	j, _ := r.LatestJob(ctx, a.ID)
	if j.Progress < 0.24 || j.Progress > 0.26 || j.ETASeconds != 600 {
		t.Fatalf("job after Renew = %+v", j)
	}
	if err := r.RequestCancel(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if cancel, err := js.Renew(ctx, c.Job.ID, c.Token, 0.3, 500, lease); err != nil || !cancel {
		t.Fatalf("Renew after RequestCancel = %v, %v", cancel, err)
	}
}

func TestJobs_RequeueExpiredThirdTimeFails(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		c := claim(t, js)
		expire(t, pool, c.Job.ID)
		n, f, err := js.RequeueExpired(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i < 3 && (n != 1 || f != 0) || i == 3 && (n != 0 || f != 1) {
			t.Fatalf("round %d: requeued %d, failed %d", i, n, f)
		}
	}
	got := jobsOf(t, pool, a.ID)
	if len(got) != 1 || got[0].State != "failed" || got[0].Code != domain.CodeInterrupted || got[0].Interruptions != 3 || got[0].HasLease {
		t.Fatalf("job = %+v", got)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingFailed]; n != 1 {
		t.Fatalf("EncodingFailed = %d", n)
	}
}

// Every encoder requeues on every beat: two at once on the same expired
// job count one interruption. The second waits for the row lock, then
// re-checks its WHERE on the new row (queued, no lease) and skips it.
func TestJobs_RequeueExpiredConcurrentCountsOnce(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	expire(t, pool, c.Job.ID)
	hold, err := pool.Begin(ctx) // both requeues queue up behind this lock
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, `SELECT 1 FROM encoding_jobs WHERE id = $1 FOR UPDATE`, c.Job.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	requeued := make([]int, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			requeued[i], _, errs[i] = js.RequeueExpired(ctx)
		}()
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("requeues waiting on the lock = %d, want 2", waiting)
		}
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || requeued[0]+requeued[1] != 1 {
		t.Fatalf("requeued %v, errors %v; want 1 in total", requeued, errs)
	}
	if got := jobsOf(t, pool, a.ID); len(got) != 1 || got[0].State != "queued" || got[0].Interruptions != 1 {
		t.Fatalf("job = %+v, want queued with 1 interruption", got)
	}
}

func TestJobs_SucceedMarksAssetEncoded(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	ctx := context.Background()
	res := app.EncodeResult{
		Probe: domain.Probe{DurationMS: 7_293_000, Width: 1920, Height: 800, HasAudio: true},
		Renditions: []domain.Rendition{
			{Name: "1080", Width: 1920, Height: 800, BitrateK: 5000},
			{Name: "360", Width: 640, Height: 266, BitrateK: 600},
		},
	}
	sup, err := js.Succeed(ctx, c.Job.ID, c.Token, res)
	if err != nil || sup {
		t.Fatalf("Succeed = %v, %v", sup, err)
	}
	cur, _ := r.Current(ctx, a.TitleID)
	if cur.State != domain.StateEncoded || cur.DurationMS != 7_293_000 || cur.Width != 1920 || cur.Height != 800 || !cur.HasAudio {
		t.Fatalf("asset = %+v", cur)
	}
	rs, err := r.Renditions(ctx, a.ID)
	if err != nil || len(rs) != 2 || rs[0] != res.Renditions[0] || rs[1] != res.Renditions[1] {
		t.Fatalf("Renditions = %+v, %v", rs, err)
	}
	got := jobsOf(t, pool, a.ID)
	if got[0].State != "succeeded" || got[0].Progress != 1 || got[0].HasLease {
		t.Fatalf("job = %+v", got)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingCompleted]; n != 1 {
		t.Fatalf("EncodingCompleted = %d", n)
	}
}

func TestJobs_SucceedOnSupersededAssetCancels(t *testing.T) {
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
	sup, err := js.Succeed(ctx, c.Job.ID, c.Token, app.EncodeResult{Probe: domain.Probe{DurationMS: 1000, Width: 640, Height: 360}})
	if err != nil || !sup {
		t.Fatalf("Succeed = %v, %v; want superseded", sup, err)
	}
	if got := jobsOf(t, pool, first.ID); got[0].State != "cancelled" || got[0].Code != domain.CodeCancelled {
		t.Fatalf("job = %+v", got)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingCompleted]; n != 0 {
		t.Fatalf("EncodingCompleted = %d", n)
	}
}

func TestJobs_FailStoresCodeAndDetail(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if err := js.Fail(context.Background(), c.Job.ID, c.Token, domain.CodeTooSmall, "320x120"); err != nil {
		t.Fatal(err)
	}
	j, _ := r.LatestJob(context.Background(), a.ID)
	if j.State != domain.JobFailed || j.ErrorCode != domain.CodeTooSmall || j.ErrorDetail != "320x120" || j.FinishedAt.IsZero() {
		t.Fatalf("job = %+v", j)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingFailed]; n != 1 {
		t.Fatalf("EncodingFailed = %d", n)
	}
}

func TestJobs_ReleaseKeepsInterruptions(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	expire(t, pool, c.Job.ID)
	if _, _, err := js.RequeueExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	c = claim(t, js)
	if err := js.Release(context.Background(), c.Job.ID, c.Token); err != nil {
		t.Fatal(err)
	}
	got := jobsOf(t, pool, a.ID)
	if got[0].State != "queued" || got[0].Interruptions != 1 || got[0].HasLease || got[0].Progress != 0 {
		t.Fatalf("job = %+v", got)
	}
}

func TestJobs_LiveTokensAndBeat(t *testing.T) {
	r, js, pool := newJobs(t)
	uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	live, err := js.LiveTokens(ctx)
	if err != nil || !live[c.Token] || len(live) != 1 {
		t.Fatalf("LiveTokens = %v, %v", live, err)
	}
	expire(t, pool, c.Job.ID)
	if live, _ := js.LiveTokens(ctx); len(live) != 0 {
		t.Fatalf("expired lease still live: %v", live)
	}
	if seen, err := r.EncoderSeen(ctx); err != nil || !seen.IsZero() {
		t.Fatalf("EncoderSeen before beat = %v, %v", seen, err)
	}
	if err := js.Beat(ctx, "enc-1"); err != nil {
		t.Fatal(err)
	}
	if seen, err := r.EncoderSeen(ctx); err != nil || time.Since(seen) > time.Minute {
		t.Fatalf("EncoderSeen = %v, %v", seen, err)
	}
}

func TestRepo_RetryOnlyAfterFailedOrCancelled(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	if err := r.Retry(ctx, a.ID, a.UploadedBy); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("Retry with queued job = %v", err)
	}
	c := claim(t, js)
	if err := r.Retry(ctx, a.ID, a.UploadedBy); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("Retry with running job = %v", err)
	}
	if err := js.Fail(ctx, c.Job.ID, c.Token, domain.CodeFFmpeg, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := r.Retry(ctx, a.ID, a.UploadedBy); err != nil {
		t.Fatalf("Retry after failure = %v", err)
	}
	if err := r.Retry(ctx, a.ID, a.UploadedBy); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("second Retry = %v", err)
	}
	got := jobsOf(t, pool, a.ID)
	if len(got) != 2 || got[1].State != "queued" {
		t.Fatalf("jobs = %+v", got)
	}
	j, _ := r.LatestJob(ctx, a.ID)
	if j.State != domain.JobQueued {
		t.Fatalf("LatestJob = %+v", j)
	}
}

func TestRepo_RetryRefusedWhenEncoded(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	ctx := context.Background()
	c := claim(t, js)
	if _, err := js.Succeed(ctx, c.Job.ID, c.Token, app.EncodeResult{Probe: domain.Probe{DurationMS: 1000, Width: 640, Height: 360}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Retry(ctx, a.ID, ""); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("Retry on encoded asset = %v", err)
	}
}

// The panel tells a dead encoder by the running job's lease.
func TestRepo_LatestJobCarriesLease(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	if _, err := js.Claim(ctx, "enc", lease); err != nil {
		t.Fatal(err)
	}
	j, err := r.LatestJob(ctx, a.ID)
	if err != nil || j == nil || j.LeaseUntil.Before(time.Now().Add(lease/2)) || j.LeaseUntil.After(time.Now().Add(2*lease)) {
		t.Fatalf("LatestJob = %+v, %v; want lease about %v ahead", j, err, lease)
	}
}

func TestRepo_RequestCancelQueuedAndRunning(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	if err := r.RequestCancel(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := jobsOf(t, pool, a.ID); got[0].State != "cancelled" {
		t.Fatalf("queued job after cancel = %+v", got)
	}
	if err := r.RequestCancel(ctx, a.ID); err != nil { // nothing active: no-op
		t.Fatal(err)
	}
	if err := r.Retry(ctx, a.ID, ""); err != nil {
		t.Fatal(err)
	}
	claim(t, js)
	if err := r.RequestCancel(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := jobsOf(t, pool, a.ID); got[1].State != "running" || !got[1].Cancel {
		t.Fatalf("running job after cancel = %+v", got)
	}
}

func TestJobs_ExpiredCancelRequestedJobIsCancelled(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if err := r.RequestCancel(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	expire(t, pool, c.Job.ID)
	if _, _, err := js.RequeueExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := jobsOf(t, pool, a.ID); got[0].State != "cancelled" || got[0].Interruptions != 0 {
		t.Fatalf("job = %+v", got)
	}
}

func TestMigration_BackfillQueuesUploadedAssets(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 5); err != nil {
		t.Fatal(err)
	}
	title := mustTitle(t, pool, "wesele")
	other := mustTitle(t, pool, "dziady")
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	ins := `INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id, created_at)
		VALUES ($1, $2, $3, 'originals/'||$4||'.mov', 'x.mov', 1, $4, $5)`
	old, cur, sup := "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "00000000-0000-0000-0000-000000000003"
	exec(sqlDB, ins, old, title, "superseded", "u1", t0)
	exec(sqlDB, ins, cur, title, "uploaded", "u2", t0.Add(time.Minute))
	exec(sqlDB, ins, sup, other, "superseded", "u3", t0)
	if _, err := p.UpTo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{old: 0, cur: 1, sup: 0} {
		if n := len(jobsOf(t, pool, id)); n != want {
			t.Errorf("asset %s: %d jobs, want %d", id, n, want)
		}
	}
}

func TestRepo_AssetStates(t *testing.T) {
	r, _, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	got, err := r.AssetStates(context.Background(), []string{a.ID, "00000000-0000-0000-0000-000000000009", "junk"})
	if err != nil || len(got) != 1 || got[a.ID] != domain.StateUploaded {
		t.Fatalf("AssetStates = %v, %v", got, err)
	}
}
