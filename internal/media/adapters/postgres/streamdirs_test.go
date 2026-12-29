package postgres_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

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
