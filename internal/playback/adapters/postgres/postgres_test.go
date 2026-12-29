package postgres_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/playback/adapters/postgres"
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
	if n, err := ss.CountSince(ctx, user, at.Add(-time.Hour)); err != nil || n != 2 {
		t.Fatalf("CountSince = %d, %v, want 2", n, err)
	}
}

func TestRecordings_PlayingAndState(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	_, title := fixture(t, pool)
	_, bare := fixture(t, pool)
	rec := postgres.NewRecordings(pool)
	addAsset(t, pool, title, "superseded")
	ready := addAsset(t, pool, title, "ready")
	addAsset(t, pool, title, "uploaded")
	addAsset(t, pool, bare, "encoded")
	if id, err := rec.Playing(ctx, title); err != nil || id != ready {
		t.Fatalf("Playing = %q, %v, want %q", id, err, ready)
	}
	if id, err := rec.Playing(ctx, bare); err != nil || id != "" {
		t.Fatalf("Playing (no ready) = %q, %v", id, err)
	}
	if st, tid, err := rec.State(ctx, ready); err != nil || st != "ready" || tid != title {
		t.Fatalf("State = %q, %q, %v", st, tid, err)
	}
	for _, id := range []string{uuid.NewString(), "not-a-uuid"} {
		if st, tid, err := rec.State(ctx, id); err != nil || st != "" || tid != "" {
			t.Fatalf("State(%q) = %q, %q, %v", id, st, tid, err)
		}
	}
	if id, err := rec.Playing(ctx, "not-a-uuid"); err != nil || id != "" {
		t.Fatalf("Playing(not-a-uuid) = %q, %v", id, err)
	}
}

func TestRecordings_ReadyAssets(t *testing.T) {
	pool := testdb.New(t)
	_, t1 := fixture(t, pool)
	_, t2 := fixture(t, pool)
	a := addAsset(t, pool, t1, "ready")
	b := addAsset(t, pool, t2, "ready")
	addAsset(t, pool, t1, "superseded")
	got, err := postgres.NewRecordings(pool).ReadyAssets(context.Background())
	slices.Sort(got)
	want := []string{a, b}
	slices.Sort(want)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ReadyAssets = %v, %v", got, err)
	}
}
