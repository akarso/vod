package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	catalogpg "github.com/akarso/vod/internal/catalog/adapters/postgres"
	catalog "github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

type failingPublisher struct{}

func (failingPublisher) Publish(context.Context, pgx.Tx, eventbus.Event) error {
	return errors.New("bus down")
}

func newRepo(t *testing.T) (*postgres.Repo, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewRepo(pool, bus, time.Now), pool
}

func mustTitle(t *testing.T, pool *pgxpool.Pool, slug string) string {
	t.Helper()
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := catalogpg.NewAdminRepo(pool, bus, time.Now).Create(context.Background(), catalog.TitleInput{
		Slug: slug, Year: 2020, DurationMin: 90,
		Texts: map[string]catalog.Translation{"pl": {Name: "Wesele", Synopsis: "Opis"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func asset(titleID, uploadID string, at time.Time) domain.Asset {
	return domain.Asset{
		ID: uuid.NewString(), TitleID: titleID, State: domain.StateUploaded,
		OriginalKey: "originals/" + uploadID + ".mov", OriginalName: "Wesele.MOV",
		SizeBytes: 5 << 30, UploadID: uploadID, UploadedBy: uuid.NewString(), CreatedAt: at,
	}
}

type event struct {
	Type    string
	Payload map[string]any
}

func events(t *testing.T, pool *pgxpool.Pool) []event {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT type, payload FROM domain_events ORDER BY occurred_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []event
	for rows.Next() {
		var e event
		var raw []byte
		if err := rows.Scan(&e.Type, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &e.Payload); err != nil {
			t.Fatal(err)
		}
		if e.Type == postgres.EventAssetUploaded {
			out = append(out, e)
		}
	}
	return out
}

func count(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM assets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRepo_InsertWritesEventInSameTx(t *testing.T) {
	r, pool := newRepo(t)
	title := mustTitle(t, pool, "wesele")
	a := asset(title, "up1", t0)
	ok, sup, err := r.Insert(context.Background(), a)
	if err != nil || !ok || len(sup) != 0 {
		t.Fatalf("Insert = %v, %v, %v", ok, sup, err)
	}
	got, err := r.Current(context.Background(), title)
	if err != nil || got == nil {
		t.Fatalf("Current = %v, %v", got, err)
	}
	if got.ID != a.ID || got.OriginalKey != a.OriginalKey || got.SizeBytes != a.SizeBytes ||
		got.UploadedBy != a.UploadedBy || got.State != domain.StateUploaded || !got.CreatedAt.Equal(t0) {
		t.Fatalf("Current = %+v, want %+v", got, a)
	}
	ev := events(t, pool)
	if len(ev) != 1 {
		t.Fatalf("events = %v", ev)
	}
	p := ev[0].Payload
	if p["asset_id"] != a.ID || p["title_id"] != title || p["size_bytes"] != float64(a.SizeBytes) || p["by_user_id"] != a.UploadedBy {
		t.Fatalf("payload = %v", p)
	}
}

func TestRepo_InsertSameUploadIDOnce(t *testing.T) {
	r, pool := newRepo(t)
	title := mustTitle(t, pool, "wesele")
	if _, _, err := r.Insert(context.Background(), asset(title, "up1", t0)); err != nil {
		t.Fatal(err)
	}
	ok, sup, err := r.Insert(context.Background(), asset(title, "up1", t0.Add(time.Minute)))
	if err != nil || ok || len(sup) != 0 {
		t.Fatalf("second Insert = %v, %v, %v", ok, sup, err)
	}
	if n := count(t, pool); n != 1 {
		t.Fatalf("rows = %d", n)
	}
	if n := len(events(t, pool)); n != 1 {
		t.Fatalf("events = %d", n)
	}
}

func TestRepo_InsertSupersedesPrevious(t *testing.T) {
	r, pool := newRepo(t)
	title := mustTitle(t, pool, "wesele")
	other := mustTitle(t, pool, "inny")
	first := asset(title, "up1", t0)
	otherA := asset(other, "up9", t0)
	for _, a := range []domain.Asset{first, otherA} {
		if _, _, err := r.Insert(context.Background(), a); err != nil {
			t.Fatal(err)
		}
	}
	second := asset(title, "up2", t0.Add(time.Hour))
	ok, sup, err := r.Insert(context.Background(), second)
	if err != nil || !ok {
		t.Fatalf("Insert = %v, %v", ok, err)
	}
	if len(sup) != 1 || sup[0].ID != first.ID || sup[0].OriginalKey != first.OriginalKey {
		t.Fatalf("superseded = %+v", sup)
	}
	cur, err := r.Current(context.Background(), title)
	if err != nil || cur == nil || cur.ID != second.ID {
		t.Fatalf("Current = %+v, %v", cur, err)
	}
	if cur, _ := r.Current(context.Background(), other); cur == nil || cur.ID != otherA.ID {
		t.Fatalf("other title touched: %+v", cur)
	}
}

func TestRepo_PublisherFailRollsBack(t *testing.T) {
	pool := testdb.New(t)
	title := mustTitle(t, pool, "wesele")
	r := postgres.NewRepo(pool, failingPublisher{}, time.Now)
	if _, _, err := r.Insert(context.Background(), asset(title, "up1", t0)); err == nil {
		t.Fatal("insert succeeded with a failing bus")
	}
	if n := count(t, pool); n != 0 {
		t.Fatalf("rows = %d", n)
	}
}

func TestRepo_CurrentNone(t *testing.T) {
	r, pool := newRepo(t)
	cur, err := r.Current(context.Background(), mustTitle(t, pool, "wesele"))
	if err != nil || cur != nil {
		t.Fatalf("Current = %+v, %v", cur, err)
	}
}

func TestRepo_KnownKeys(t *testing.T) {
	r, pool := newRepo(t)
	title := mustTitle(t, pool, "wesele")
	if _, _, err := r.Insert(context.Background(), asset(title, "up1", t0)); err != nil {
		t.Fatal(err)
	}
	got, err := r.KnownKeys(context.Background(), []string{"originals/up1.mov", "originals/zzz.mov"})
	if err != nil {
		t.Fatal(err)
	}
	if !got["originals/up1.mov"] || got["originals/zzz.mov"] || len(got) != 1 {
		t.Fatalf("KnownKeys = %v", got)
	}
}

func TestTitles_Exists(t *testing.T) {
	pool := testdb.New(t)
	id := mustTitle(t, pool, "wesele")
	ts := postgres.NewTitles(pool)
	for _, c := range []struct {
		id   string
		want bool
	}{{id, true}, {uuid.NewString(), false}, {"nope", false}} {
		got, err := ts.Exists(context.Background(), c.id)
		if err != nil || got != c.want {
			t.Errorf("Exists(%q) = %v, %v", c.id, got, err)
		}
	}
}

func TestRepo_SavedSize(t *testing.T) {
	r, pool := newRepo(t)
	title := mustTitle(t, pool, "wesele")
	if _, _, err := r.Insert(context.Background(), asset(title, "up1", t0)); err != nil {
		t.Fatal(err)
	}
	if n, ok, err := r.SavedSize(context.Background(), "up1"); err != nil || !ok || n != 5<<30 {
		t.Fatalf("SavedSize(up1) = %d, %v, %v", n, ok, err)
	}
	if _, ok, err := r.SavedSize(context.Background(), "nope"); err != nil || ok {
		t.Fatalf("SavedSize(nope) = %v, %v", ok, err)
	}
}
