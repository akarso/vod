package postgres_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/migrations"
)

// Every recording ready before PR 2 plays from encoded/<id>/stream: the
// migration records that directory as its current one, and only that.
func TestMigration10_EveryReadyHasOneCurrent(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 9); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id, created_at)
		VALUES ($1, $2, $3, 'originals/'||$4||'.mov', 'x.mov', 1, $4, $5)`
	r1, r2, enc, sup := "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002",
		"00000000-0000-0000-0000-000000000003", "00000000-0000-0000-0000-000000000004"
	t1, t2 := mustTitle(t, pool, "wesele"), mustTitle(t, pool, "dziady")
	for _, a := range [][]any{{r1, t1, "ready", "u1"}, {r2, t2, "ready", "u2"}, {enc, t1, "encoded", "u3"}, {sup, t2, "superseded", "u4"}} {
		if _, err := sqlDB.ExecContext(ctx, ins, append(a, t0)...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.UpTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
	type row struct{ dir, state string }
	got := map[string][]row{}
	rows, err := pool.Query(ctx, `SELECT asset_id::text, dir, state FROM asset_stream_dirs ORDER BY asset_id, dir`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var r row
		if err := rows.Scan(&id, &r.dir, &r.state); err != nil {
			t.Fatal(err)
		}
		got[id] = append(got[id], r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{r1, r2} {
		if len(got[id]) != 1 || got[id][0] != (row{"stream", "current"}) {
			t.Errorf("ready %s: rows %v, want one stream/current", id, got[id])
		}
	}
	for _, id := range []string{enc, sup} {
		if len(got[id]) != 0 {
			t.Errorf("%s: rows %v, want none", id, got[id])
		}
	}
	// and back down cleanly
	if _, err := p.DownTo(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
}

// The database refuses directory names nginx would not serve (or that
// would leave the recording's directory) and a second current directory.
func TestStreamDirs_Constraints(t *testing.T) {
	r, pool := newRepo(t)
	ctx := context.Background()
	title := mustTitle(t, pool, "wesele")
	if _, _, err := r.Insert(ctx, asset(title, "up1", t0)); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM assets WHERE upload_id = 'up1'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ($1, $2, $3)`
	for _, bad := range []string{"..", "stream-01", "stream-0", "stream-1000000000", "stream.old-1", "x"} {
		if _, err := pool.Exec(ctx, ins, id, bad, "pending"); err == nil {
			t.Errorf("dir %q accepted", bad)
		}
	}
	if _, err := pool.Exec(ctx, ins, id, "stream-1", "bogus"); err == nil {
		t.Error("state bogus accepted")
	}
	if _, err := pool.Exec(ctx, ins, id, "stream-1", "current"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, ins, id, "stream-2", "current"); err == nil {
		t.Error("second current directory accepted")
	}
	if _, err := pool.Exec(ctx, ins, id, "stream-999999999", "retired"); err != nil {
		t.Errorf("nine digits refused: %v", err)
	}
}

type dirRow struct {
	Dir, State string
	Retired    bool // retired_at is set
}

func dirsOf(t *testing.T, pool *pgxpool.Pool, assetID string) []dirRow {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT dir, state, retired_at IS NOT NULL FROM asset_stream_dirs WHERE asset_id = $1 ORDER BY dir`, assetID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []dirRow
	for rows.Next() {
		var d dirRow
		if err := rows.Scan(&d.Dir, &d.State, &d.Retired); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func sameDirs(a, b []dirRow) bool {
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

func TestReserveStreamDir_Numbers(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	for i, want := range []string{"stream-1", "stream-2"} {
		dir, cur, err := js.ReserveStreamDir(ctx, c.Job.ID, c.Token)
		if err != nil || dir != want || cur != "" {
			t.Fatalf("reserve %d = %q, %q, %v; want %s and no current", i, dir, cur, err, want)
		}
	}
	if got := dirsOf(t, pool, a.ID); !sameDirs(got, []dirRow{{"stream-1", "pending", false}, {"stream-2", "pending", false}}) {
		t.Fatalf("dirs = %+v", got)
	}
}

// A recording packaged before PR 2 (the migration's stream/current row)
// names its current directory, which the new version is compared with.
func TestReserveStreamDir_NamesLegacyCurrent(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	// as the migration recorded a recording packaged before PR 2
	if _, err := pool.Exec(ctx, `UPDATE asset_stream_dirs SET dir = 'stream' WHERE asset_id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	dir, cur, err := js.ReserveStreamDir(ctx, c.Job.ID, c.Token)
	if err != nil || dir != "stream-2" || cur != "stream" {
		t.Fatalf("reserve = %q, %q, %v", dir, cur, err)
	}
}

func TestReserveStreamDir_LostLease(t *testing.T) {
	r, js, pool := newJobs(t)
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if _, _, err := js.ReserveStreamDir(context.Background(), c.Job.ID, "00000000-0000-0000-0000-00000000dead"); !errors.Is(err, app.ErrLeaseLost) {
		t.Fatalf("err = %v, want ErrLeaseLost", err)
	}
	if got := dirsOf(t, pool, a.ID); len(got) != 0 {
		t.Fatalf("dirs = %+v", got)
	}
}

func TestReady_FirstPackaging(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if sup, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil || sup {
		t.Fatal(sup, err)
	}
	dir, _, err := js.ReserveStreamDir(ctx, c.Job.ID, c.Token)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := js.Ready(ctx, c.Job.ID, c.Token, 0, dir); err != nil || res.Superseded || res.DirGone {
		t.Fatalf("Ready = %+v, %v", res, err)
	}
	if got := dirsOf(t, pool, a.ID); !sameDirs(got, []dirRow{{"stream-1", "current", false}}) {
		t.Fatalf("dirs = %+v", got)
	}
}

func TestReady_MarksCurrentRetiresPrevious(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	dir, _, err := js.ReserveStreamDir(ctx, c.Job.ID, c.Token)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := js.Ready(ctx, c.Job.ID, c.Token, 1, dir); err != nil || res.DirGone {
		t.Fatalf("Ready = %+v, %v", res, err)
	}
	want := []dirRow{{"stream-1", "retired", true}, {"stream-2", "current", false}}
	if got := dirsOf(t, pool, a.ID); !sameDirs(got, want) {
		t.Fatalf("dirs = %+v, want %+v", got, want)
	}
}

// The sweep removed a hung encoder's reservation: Ready keeps the old
// directory current and gives the job back, so it is packaged again.
func TestReady_DirGone(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	dir, _, err := js.ReserveStreamDir(ctx, c.Job.ID, c.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM asset_stream_dirs WHERE asset_id = $1 AND dir = $2`, a.ID, dir); err != nil {
		t.Fatal(err)
	}
	res, err := js.Ready(ctx, c.Job.ID, c.Token, 1, dir)
	if err != nil || !res.DirGone {
		t.Fatalf("Ready = %+v, %v; want DirGone", res, err)
	}
	if got := dirsOf(t, pool, a.ID); !sameDirs(got, []dirRow{{"stream-1", "current", false}}) {
		t.Fatalf("dirs = %+v", got)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "queued/repack"}) {
		t.Fatalf("jobs = %v, want the repack back in the queue", got)
	}
}

// Every packaging reserves its directory: Ready without one is refused
// and changes nothing.
func TestReady_EmptyDirRefused(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Ready(ctx, c.Job.ID, c.Token, 0, ""); err == nil {
		t.Fatal("Ready without a directory accepted")
	}
	if st := stateOf(t, pool, a.ID); st != domain.StateEncoded {
		t.Fatalf("asset %s, want encoded", st)
	}
	if got := dirsOf(t, pool, a.ID); len(got) != 0 {
		t.Fatalf("dirs = %+v", got)
	}
}

func supersededAt(t *testing.T, pool *pgxpool.Pool, id string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT superseded_at FROM assets WHERE id = $1`, id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// Both ways a recording is superseded record when: the grace period runs
// from then.
func TestSupersede_SetsSupersededAt(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	b := asset(a.TitleID, "up-2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, b); err != nil {
		t.Fatal(err)
	}
	c := asset(a.TitleID, "up-3", t0.Add(2*time.Minute)) // supersedes b at upload
	if _, _, err := r.Insert(ctx, c); err != nil {
		t.Fatal(err)
	}
	if at := supersededAt(t, pool, b.ID); at == nil || time.Since(*at) > time.Minute {
		t.Fatalf("superseded at upload: %v", at)
	}
	if at := supersededAt(t, pool, a.ID); at != nil {
		t.Fatalf("ready recording superseded at upload: %v", at)
	}
	toReady(t, js) // c becomes ready: a goes
	if at := supersededAt(t, pool, a.ID); at == nil || time.Since(*at) > time.Minute {
		t.Fatalf("superseded at Ready: %v", at)
	}
}

// PrevReady names the recording viewers watched until this Ready: only it
// can have sessions on its stream.
func TestReady_PrevReady(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if res, err := readyIn(ctx, js, c.Job.ID, c.Token, 0); err != nil || res.PrevReady != "" {
		t.Fatalf("first recording: %+v, %v", res, err)
	}
	b := asset(a.TitleID, "up-2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, b); err != nil {
		t.Fatal(err)
	}
	c = claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	res, err := readyIn(ctx, js, c.Job.ID, c.Token, 0)
	if err != nil || res.PrevReady != a.ID || len(res.Replaced) != 1 || res.Replaced[0].ID != a.ID {
		t.Fatalf("replacing: %+v, %v", res, err)
	}
}

func near(a, b time.Time) bool { d := a.Sub(b); return d < 5*time.Second && d > -5*time.Second }

// The directories kept for running sessions, freed from date + deleteAfter.
func TestHeldStreamDirs(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	a := uploaded(t, r, pool, "wesele")
	exec(`UPDATE assets SET state = 'ready' WHERE id = $1`, a.ID)
	exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state, retired_at) VALUES
		($1, 'stream-1', 'retired', clock_timestamp() - interval '7 hours'),
		($1, 'stream-2', 'retired', clock_timestamp() - interval '1 hour'),
		($1, 'stream-3', 'current', NULL)`, a.ID)
	s := uploaded(t, r, pool, "dziady")
	exec(`UPDATE assets SET state = 'superseded', superseded_at = clock_timestamp() - interval '2 hours' WHERE id = $1`, s.ID)
	exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state, retired_at) VALUES
		($1, 'stream-1', 'retired', clock_timestamp() - interval '5 hours'),
		($1, 'stream-2', 'current', NULL)`, s.ID)
	e := uploaded(t, r, pool, "balladyna")
	exec(`UPDATE assets SET state = 'superseded' WHERE id = $1`, e.ID) // superseded before PR 2b: no date
	exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ($1, 'stream', 'current')`, e.ID)

	const after = 6*time.Hour + 11*time.Minute
	got, err := r.HeldStreamDirs(ctx, after)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	want := map[string]time.Time{
		a.ID + "/stream-1": now.Add(-7*time.Hour + after),
		a.ID + "/stream-2": now.Add(-time.Hour + after),
		s.ID + "/stream-1": now.Add(-2*time.Hour + after), // the recording's date, not the directory's
		s.ID + "/stream-2": now.Add(-2*time.Hour + after),
		e.ID + "/stream":   now,
	}
	if len(got) != len(want) {
		t.Fatalf("HeldStreamDirs = %+v", got)
	}
	for _, h := range got {
		w, ok := want[h.AssetID+"/"+h.Dir]
		if !ok || !near(h.From, w) {
			t.Errorf("%s/%s from %v, want %v", h.AssetID, h.Dir, h.From, w)
		}
	}
	exec(`DELETE FROM asset_stream_dirs WHERE asset_id = $1 AND dir = 'stream-1'`, a.ID)
	if got, _ := r.HeldStreamDirs(ctx, after); len(got) != len(want)-1 {
		t.Fatalf("after the row went: %+v", got)
	}
}

// What the sweep may delete is decided by the database's clock.
func TestSweepInfo_ExpiredInSQL(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	a := uploaded(t, r, pool, "wesele")
	exec(`UPDATE assets SET state = 'ready' WHERE id = $1`, a.ID)
	exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state, created_at, retired_at) VALUES
		($1, 'stream',   'retired', clock_timestamp(), clock_timestamp() - interval '7 hours'),
		($1, 'stream-1', 'retired', clock_timestamp(), clock_timestamp() - interval '1 hour'),
		($1, 'stream-2', 'retired', clock_timestamp(), NULL),
		($1, 'stream-3', 'pending', clock_timestamp() - interval '25 hours', NULL),
		($1, 'stream-4', 'pending', clock_timestamp() - interval '1 hour', NULL),
		($1, 'stream-5', 'current', clock_timestamp() - interval '90 days', NULL)`, a.ID)
	s := uploaded(t, r, pool, "dziady")
	exec(`UPDATE assets SET state = 'superseded', superseded_at = clock_timestamp() - interval '7 hours' WHERE id = $1`, s.ID)
	f := uploaded(t, r, pool, "balladyna")
	exec(`UPDATE assets SET state = 'superseded', superseded_at = clock_timestamp() - interval '1 hour' WHERE id = $1`, f.ID)
	e := uploaded(t, r, pool, "kordian")
	exec(`UPDATE assets SET state = 'superseded' WHERE id = $1`, e.ID) // no date
	const gone = "00000000-0000-0000-0000-000000000009"

	got, err := r.SweepInfo(ctx, []string{a.ID, s.ID, f.ID, e.ID, gone, "not-a-uuid"}, 6*time.Hour+11*time.Minute, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]app.AssetSweep{
		a.ID: {State: domain.StateReady, Dirs: map[string]app.DirSweep{
			"stream":   {State: "retired", Expired: true},
			"stream-1": {State: "retired"},
			"stream-2": {State: "retired", Expired: true}, // no date: expired
			"stream-3": {State: "pending", Expired: true},
			"stream-4": {State: "pending"},
			"stream-5": {State: "current"},
		}},
		s.ID: {State: domain.StateSuperseded, Expired: true, Dirs: map[string]app.DirSweep{}},
		f.ID: {State: domain.StateSuperseded, Dirs: map[string]app.DirSweep{}},
		e.ID: {State: domain.StateSuperseded, Expired: true, Dirs: map[string]app.DirSweep{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SweepInfo =\n%v\nwant\n%v", got, want)
	}
}

// The row deletes never take what a session may still be given.
func TestDeleteStreamDirRows_Guarded(t *testing.T) {
	r, _, pool := newJobs(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(id string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM asset_stream_dirs WHERE asset_id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	a := uploaded(t, r, pool, "wesele")
	exec(`UPDATE assets SET state = 'ready' WHERE id = $1`, a.ID)
	exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state, created_at, retired_at) VALUES
		($1, 'stream',   'retired', clock_timestamp(), clock_timestamp() - interval '7 hours'),
		($1, 'stream-1', 'retired', clock_timestamp(), clock_timestamp() - interval '1 hour'),
		($1, 'stream-2', 'current', clock_timestamp() - interval '90 days', NULL),
		($1, 'stream-3', 'pending', clock_timestamp() - interval '25 hours', NULL),
		($1, 'stream-4', 'pending', clock_timestamp() - interval '1 hour', NULL)`, a.ID)
	const after, orphan = 6*time.Hour + 11*time.Minute, 24 * time.Hour
	for dir, want := range map[string]bool{"stream": true, "stream-1": false, "stream-2": false, "stream-3": true, "stream-4": false, "stream-9": false} {
		got, err := r.DeleteExpiredStreamDirRow(ctx, a.ID, dir, after, orphan)
		if err != nil || got != want {
			t.Errorf("DeleteExpiredStreamDirRow(%s) = %v, %v; want %v", dir, got, err, want)
		}
	}
	if err := r.DeleteStreamDirRows(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if n := count(a.ID); n != 3 {
		t.Fatalf("rows of a ready recording = %d, want 3 (unexpired kept, all-rows delete refused)", n)
	}
	exec(`UPDATE assets SET state = 'superseded' WHERE id = $1`, a.ID)
	if err := r.DeleteStreamDirRows(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if n := count(a.ID); n != 0 {
		t.Fatalf("rows of a superseded recording = %d, want 0", n)
	}
}
