package postgres_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/entitlement/adapters/postgres"
	"github.com/akarso/vod/internal/entitlement/app"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, pool *pgxpool.Pool, free bool) (user, title string) {
	t.Helper()
	user, title = uuid.NewString(), uuid.NewString()
	exec(t, pool, `INSERT INTO users (id, email, kind, role) VALUES ($1, $2, 'registered', 'editor')`, user, user+"@x.pl")
	exec(t, pool, `INSERT INTO titles (id, slug, free_for_viewers) VALUES ($1, $2, $3)`, title, "t-"+title[:8], free)
	return user, title
}

func rows(t *testing.T, pool *pgxpool.Pool, user, title string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM entitlements WHERE account_id = $1 AND title_id = $2`, user, title).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func setup(t *testing.T) (*pgxpool.Pool, *app.Service) {
	t.Helper()
	pool := testdb.New(t)
	return pool, app.NewService(postgres.New(pool), time.Now)
}

func TestGrantFree_OnceEvenInParallel(t *testing.T) {
	pool, svc := setup(t)
	user, title := fixture(t, pool, true)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- svc.GrantFree(context.Background(), user, title) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := rows(t, pool, user, title); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestGrantFree_NotFreeInsertsNothing(t *testing.T) {
	pool, svc := setup(t)
	user, title := fixture(t, pool, false)
	if err := svc.GrantFree(context.Background(), user, title); err != nil {
		t.Fatal(err)
	}
	if n := rows(t, pool, user, title); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

func TestCanWatch_FollowsSwitch(t *testing.T) {
	pool, svc := setup(t)
	ctx := context.Background()
	user, title := fixture(t, pool, true)
	if err := svc.GrantFree(ctx, user, title); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		if ok, err := svc.CanWatch(ctx, user, title); err != nil || ok != want {
			t.Fatalf("CanWatch = %v, %v; want %v", ok, err, want)
		}
	}
	check(true)
	exec(t, pool, `UPDATE titles SET free_for_viewers = false WHERE id = $1`, title)
	check(false)
	exec(t, pool, `UPDATE titles SET free_for_viewers = true WHERE id = $1`, title)
	check(true)
	if n := rows(t, pool, user, title); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestCanWatch_ExpiredRow(t *testing.T) {
	pool, svc := setup(t)
	ctx := context.Background()
	user, title := fixture(t, pool, false)
	grant := func(expires any) {
		exec(t, pool, `DELETE FROM entitlements`)
		exec(t, pool, `INSERT INTO entitlements (id, account_id, title_id, source, expires_at) VALUES ($1, $2, $3, 'admin', $4)`, uuid.NewString(), user, title, expires)
	}
	for _, c := range []struct {
		name    string
		expires any
		want    bool
	}{
		{"past", time.Now().Add(-time.Minute), false},
		{"future", time.Now().Add(time.Hour), true},
		{"no end", nil, true},
	} {
		grant(c.expires)
		if ok, err := svc.CanWatch(ctx, user, title); err != nil || ok != c.want {
			t.Fatalf("%s: CanWatch = %v, %v; want %v", c.name, ok, err, c.want)
		}
	}
}

func TestMayWatch_NoRowNoWrite(t *testing.T) {
	pool, svc := setup(t)
	ctx := context.Background()
	user, free := fixture(t, pool, true)
	_, paid := fixture(t, pool, false)
	if ok, err := svc.MayWatch(ctx, user, free); err != nil || !ok {
		t.Fatalf("free: %v, %v", ok, err)
	}
	if n := rows(t, pool, user, free); n != 0 {
		t.Fatalf("MayWatch wrote %d rows", n)
	}
	if ok, err := svc.MayWatch(ctx, user, paid); err != nil || ok {
		t.Fatalf("not free: %v, %v", ok, err)
	}
	for _, bad := range [][2]string{{user, "not-a-uuid"}, {"", free}, {"not-a-uuid", free}} {
		if ok, err := svc.MayWatch(ctx, bad[0], bad[1]); err != nil || ok {
			t.Fatalf("bad ids %q: %v, %v", bad, ok, err)
		}
	}
}

func TestDelete_Restricted(t *testing.T) {
	pool, svc := setup(t)
	ctx := context.Background()
	user, title := fixture(t, pool, true)
	if err := svc.GrantFree(ctx, user, title); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM titles WHERE id = $1`, title); err == nil {
		t.Fatal("title with an entitlement deleted")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, user); err == nil {
		t.Fatal("user with an entitlement deleted")
	}
}
