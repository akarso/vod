package postgres_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/playback/adapters/postgres"
	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, pool *pgxpool.Pool) (user, title string) {
	t.Helper()
	user, title = uuid.NewString(), uuid.NewString()
	exec(t, pool, `INSERT INTO users (id, email, kind, role) VALUES ($1, $2, 'registered', 'editor')`, user, user+"@x.pl")
	exec(t, pool, `INSERT INTO titles (id, slug) VALUES ($1, $2)`, title, "t-"+title[:8])
	return user, title
}

func addAsset(t *testing.T, pool *pgxpool.Pool, title, state string) string {
	t.Helper()
	id := uuid.NewString()
	exec(t, pool, `INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id)
		VALUES ($1, $2, $3, $4, 'a.mov', 1, $5)`, id, title, state, "originals/"+id, id)
	return id
}

func TestSessions_CreateGetCount(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	user, title := fixture(t, pool)
	other, _ := fixture(t, pool)
	a := addAsset(t, pool, title, "ready")
	ss := postgres.NewSessions(pool)
	at := time.Date(2026, 12, 29, 10, 0, 0, 123456789, time.UTC)
	s := domain.Session{ID: domain.NewSessionID(), Kind: domain.KindPreview, AccountID: user, TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: at}
	if err := ss.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	got, err := ss.Get(ctx, s.ID)
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	want := s
	want.CreatedAt = at.Truncate(time.Microsecond)
	if got.CreatedAt = got.CreatedAt.UTC(); *got != want {
		t.Fatalf("Get = %+v, want %+v", *got, want)
	}
	if got, err := ss.Get(ctx, domain.NewSessionID()); got != nil || err != nil {
		t.Fatalf("Get unknown = %v, %v", got, err)
	}
	for _, c := range []struct {
		acc string
		at  time.Time
	}{{user, at.Add(-2 * time.Hour)}, {user, at.Add(time.Minute)}, {other, at.Add(time.Minute)}} {
		if err := ss.Create(ctx, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindPreview, AccountID: c.acc, TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: c.at}); err != nil {
			t.Fatal(err)
		}
	}
}

// The limit holds when parallel starts of both kinds race: the count and
// the insert are one step per account.
func TestCreateLimited_Parallel(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	user, title := fixture(t, pool)
	a := addAsset(t, pool, title, "ready")
	ss := postgres.NewSessions(pool).WithLockWait(time.Minute) // the test holds everyone back on purpose
	now := time.Now()
	session := func(k domain.Kind, at time.Time) domain.Session {
		return domain.Session{ID: domain.NewSessionID(), Kind: k, AccountID: user, TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: at}
	}
	for i := range 29 {
		k := domain.KindPreview
		if i%2 == 1 {
			k = domain.KindViewer
		}
		if err := ss.Create(ctx, session(k, now.Add(-30*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 { // older than the window: not counted
		if err := ss.Create(ctx, session(domain.KindViewer, now.Add(-2*time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	// Hold back inserts (not counts) until all six starts are waiting, so
	// without the per-account lock each would count 29 and insert.
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx) //nolint:errcheck // committed below
	if _, err := hold.Exec(ctx, `LOCK TABLE playback_sessions IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 6)
	var wg sync.WaitGroup
	for i := range 6 {
		k := domain.KindPreview
		if i%2 == 1 {
			k = domain.KindViewer
		}
		wg.Go(func() { errs <- ss.CreateLimited(ctx, session(k, now), now.Add(-time.Hour), 30) })
	}
	deadline := time.Now().Add(10 * time.Second)
	for waiting := 0; waiting < 6; {
		if time.Now().After(deadline) {
			t.Fatalf("only %d starts waiting after 10 s", waiting)
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(errs)
	ok, limited := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, app.ErrLimit):
			limited++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || limited != 5 {
		t.Fatalf("ok %d, limited %d; want 1 and 5", ok, limited)
	}
}

func addDir(t *testing.T, pool *pgxpool.Pool, asset, dir, state string) {
	t.Helper()
	exec(t, pool, `INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ($1, $2, $3)`, asset, dir, state)
}

func TestPlaying_ReturnsCurrentDir(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	_, title := fixture(t, pool)
	_, bare := fixture(t, pool)
	_, rowless := fixture(t, pool)
	rec := postgres.NewRecordings(pool)
	old := addAsset(t, pool, title, "superseded")
	addDir(t, pool, old, "stream", "retired")
	ready := addAsset(t, pool, title, "ready")
	addDir(t, pool, ready, "stream", "retired")
	addDir(t, pool, ready, "stream-2", "current")
	addDir(t, pool, ready, "stream-3", "pending")
	addAsset(t, pool, title, "uploaded")
	addAsset(t, pool, bare, "encoded")
	addAsset(t, pool, rowless, "ready")
	if id, dir, err := rec.Playing(ctx, title); err != nil || id != ready || dir != "stream-2" {
		t.Fatalf("Playing = %q, %q, %v, want %q stream-2", id, dir, err, ready)
	}
	for _, tid := range []string{bare, rowless, "not-a-uuid"} {
		if id, dir, err := rec.Playing(ctx, tid); err != nil || id != "" || dir != "" {
			t.Fatalf("Playing(%s) = %q, %q, %v", tid, id, dir, err)
		}
	}
}

// A session renews within the grace period after its recording is
// replaced or its directory retired, by the database's clock; a missing
// date means the grace period is over.
func TestSessionStream_GraceInSQL(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	_, title := fixture(t, pool)
	rec := postgres.NewRecordings(pool)
	const grace = 6 * time.Hour
	a := addAsset(t, pool, title, "ready")
	addDir(t, pool, a, "stream-1", "current")
	exec(t, pool, `INSERT INTO asset_stream_dirs (asset_id, dir, state, retired_at) VALUES
		($1, 'stream', 'retired', clock_timestamp() - interval '5 hours'),
		($1, 'stream-2', 'retired', clock_timestamp() - interval '7 hours'),
		($1, 'stream-3', 'retired', NULL)`, a)
	addDir(t, pool, a, "stream-4", "pending")
	in := addAsset(t, pool, title, "superseded")
	exec(t, pool, `UPDATE assets SET superseded_at = clock_timestamp() - interval '5 hours' WHERE id = $1`, in)
	addDir(t, pool, in, "stream-1", "current")
	past := addAsset(t, pool, title, "superseded")
	exec(t, pool, `UPDATE assets SET superseded_at = clock_timestamp() - interval '7 hours' WHERE id = $1`, past)
	addDir(t, pool, past, "stream-1", "current")
	undated := addAsset(t, pool, title, "superseded") // superseded before PR 2b
	addDir(t, pool, undated, "stream", "current")
	enc := addAsset(t, pool, title, "encoded")
	addDir(t, pool, enc, "stream-1", "current")
	ok, dirOnly, assetOnly, none := app.StreamAccess{AssetOK: true, DirOK: true}, app.StreamAccess{DirOK: true}, app.StreamAccess{AssetOK: true}, app.StreamAccess{}
	for _, c := range []struct {
		asset, dir string
		want       app.StreamAccess
	}{
		{a, "stream-1", ok},
		{a, "stream", ok},
		{a, "stream-2", assetOnly},
		{a, "stream-3", assetOnly},
		{a, "stream-4", assetOnly},
		{a, "stream-9", assetOnly},
		{in, "stream-1", ok},
		{past, "stream-1", dirOnly},
		{undated, "stream", dirOnly},
		{enc, "stream-1", dirOnly},
		{uuid.NewString(), "stream", none},
		{"not-a-uuid", "stream", none},
	} {
		got, err := rec.SessionStream(ctx, c.asset, c.dir, grace)
		if err != nil || got != c.want {
			t.Errorf("SessionStream(%s, %s) = %+v, %v; want %+v", c.asset, c.dir, got, err, c.want)
		}
	}
}

func TestReadyAssets_WithDir(t *testing.T) {
	pool := testdb.New(t)
	_, t1 := fixture(t, pool)
	_, t2 := fixture(t, pool)
	a := addAsset(t, pool, t1, "ready")
	addDir(t, pool, a, "stream", "retired")
	addDir(t, pool, a, "stream-4", "current")
	b := addAsset(t, pool, t2, "ready") // no current row: doctor reports it
	s := addAsset(t, pool, t1, "superseded")
	addDir(t, pool, s, "stream", "retired")
	got, err := postgres.NewRecordings(pool).ReadyAssets(context.Background())
	want := []app.ReadyAsset{{ID: a, Dir: "stream-4"}, {ID: b}}
	sort := func(x []app.ReadyAsset) {
		slices.SortFunc(x, func(p, q app.ReadyAsset) int { return strings.Compare(p.ID, q.ID) })
	}
	sort(got)
	sort(want)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ReadyAssets = %v, %v; want %v", got, err, want)
	}
}

func TestTitles_Published(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	_, title := fixture(t, pool)
	ts := postgres.NewTitles(pool)
	check := func(id string, want bool) {
		t.Helper()
		if ok, err := ts.Published(ctx, id); err != nil || ok != want {
			t.Fatalf("Published(%s) = %v, %v; want %v", id, ok, err, want)
		}
	}
	check(title, false)
	exec(t, pool, `UPDATE titles SET published = true WHERE id = $1`, title)
	check(title, true)
	check(uuid.NewString(), false)
	check("not-a-uuid", false)
}

// A start waiting on the account's lock gives up after a short time and
// answers limit, instead of holding a pool connection indefinitely.
func TestCreateLimited_LockWaitIsBounded(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	user, title := fixture(t, pool)
	a := addAsset(t, pool, title, "ready")
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx) //nolint:errcheck // only releases the lock
	if _, err := hold.Exec(ctx, `SELECT pg_advisory_xact_lock(3, hashtext($1::text))`, user); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = postgres.NewSessions(pool).WithLockWait(100*time.Millisecond).CreateLimited(ctx, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: user, TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: start}, start.Add(-time.Hour), 30)
	if !errors.Is(err, app.ErrBusy) || !errors.Is(err, app.ErrLimit) || time.Since(start) > 2*time.Second {
		t.Fatalf("waited %v: %v", time.Since(start), err)
	}
}

func TestSessions_CountSince(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	user, title := fixture(t, pool)
	a := addAsset(t, pool, title, "ready")
	ss := postgres.NewSessions(pool)
	now := time.Now()
	for _, at := range []time.Time{now.Add(-2 * time.Hour), now.Add(-time.Minute), now} {
		if err := ss.Create(ctx, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: user, TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := ss.CountSince(ctx, user, now.Add(-time.Hour)); err != nil || n != 2 {
		t.Fatalf("CountSince = %d, %v", n, err)
	}
}

// The lock key is the canonical id: another spelling of the same account
// waits on the same lock.
func TestCreateLimited_LockKeyIsCanonical(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	user, title := fixture(t, pool)
	a := addAsset(t, pool, title, "ready")
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx) //nolint:errcheck // only releases the lock
	if _, err := hold.Exec(ctx, `SELECT pg_advisory_xact_lock(3, hashtext($1::text))`, user); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	err = postgres.NewSessions(pool).WithLockWait(100*time.Millisecond).CreateLimited(ctx, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: strings.ToUpper(user), TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: now}, now.Add(-time.Hour), 30)
	if !errors.Is(err, app.ErrBusy) {
		t.Fatalf("upper-case id took another lock: %v", err)
	}
}

// The short wait is for the account lock only: the insert still waits for
// a panel edit holding the title row.
func TestCreateLimited_InsertWaitsForTitleRow(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	user, title := fixture(t, pool)
	a := addAsset(t, pool, title, "ready")
	edit, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer edit.Rollback(ctx) //nolint:errcheck // committed below; frees the connection on a failure path
	if _, err := edit.Exec(ctx, `SELECT 1 FROM titles WHERE id = $1 FOR UPDATE`, title); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	now := time.Now()
	go func() {
		done <- postgres.NewSessions(pool).WithLockWait(100*time.Millisecond).CreateLimited(ctx, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: user, TitleID: title, AssetID: a, StreamDir: "stream", CreatedAt: now}, now.Add(-time.Hour), 30)
	}()
	time.Sleep(500 * time.Millisecond)
	if err := edit.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("start failed behind a panel edit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("start still waiting 10 s after the panel edit ended")
	}
}

func TestSessions_CountSinceMalformedID(t *testing.T) {
	pool := testdb.New(t)
	if n, err := postgres.NewSessions(pool).CountSince(context.Background(), "not-a-uuid", time.Now()); n != 0 || err != nil {
		t.Fatalf("%d, %v", n, err)
	}
}
