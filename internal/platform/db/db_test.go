package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

func tableExists(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name string) bool {
	t.Helper()
	var ok bool
	if err := q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestMigrate_CreatesTables(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	for _, tbl := range []string{"domain_events", "processed_events"} {
		if !tableExists(t, ctx, pool, tbl) {
			t.Errorf("table %s missing after Migrate", tbl)
		}
	}
}

func TestMigrate_IsIdempotent(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	if err := db.Migrate(ctx, pool.Config().ConnString()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

func TestWithTx_RollsBackOnError(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	boom := errors.New("boom")
	err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO domain_events(id,type,payload) VALUES (gen_random_uuid(),'x','{}')`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM domain_events`).Scan(&n)
	if n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

func TestWithTx_RollsBackOnPanic(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	func() {
		defer func() { _ = recover() }()
		_ = db.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(ctx, `INSERT INTO domain_events(id,type,payload) VALUES (gen_random_uuid(),'x','{}')`)
			panic("kaboom")
		})
	}()
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM domain_events`).Scan(&n)
	if n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

func TestWithTx_CommitsOnSuccess(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO domain_events(id,type,payload) VALUES (gen_random_uuid(),'x','{}')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM domain_events`).Scan(&n)
	if n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestOpen_PoolSize(t *testing.T) {
	ctx := context.Background()
	url := testdb.New(t).Config().ConnString()
	p, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if got := p.Config().MaxConns; got != db.DefaultMaxConns {
		t.Fatalf("default MaxConns = %d, want %d", got, db.DefaultMaxConns)
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	q, err := db.Open(ctx, url+sep+"pool_max_conns=3")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if got := q.Config().MaxConns; got != 3 { // below 4: never pgxpool's own default
		t.Fatalf("pool_max_conns in the URL: MaxConns = %d, want 3", got)
	}
}
