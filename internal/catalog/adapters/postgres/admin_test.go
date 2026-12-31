package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/catalog/adapters/postgres"
	"github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
)

func newAdmin(t *testing.T) (*postgres.AdminRepo, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewAdminRepo(pool, bus, time.Now), pool
}

type failingPublisher struct{}

func (failingPublisher) Publish(context.Context, pgx.Tx, eventbus.Event) error {
	return errors.New("bus down")
}

func in(slug string) domain.TitleInput {
	return domain.TitleInput{Slug: slug, Year: 2020, DurationMin: 90, Texts: map[string]domain.Translation{
		"pl": {Name: "Wesele", Synopsis: "Opis"}, "en": {Name: "The Wedding"},
	}}
}

type event struct {
	Type    string
	Payload map[string]string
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
		out = append(out, e)
	}
	return out
}

func mustCreate(t *testing.T, r *postgres.AdminRepo, slug string) string {
	t.Helper()
	id, err := r.Create(context.Background(), in(slug))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustGet(t *testing.T, r *postgres.AdminRepo, id string) domain.AdminTitle {
	t.Helper()
	got, err := r.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRepo_CreateAndGet(t *testing.T) {
	r, _ := newAdmin(t)
	id := mustCreate(t, r, "wesele")
	got := mustGet(t, r, id)
	if got.Slug != "wesele" || got.Year != 2020 || got.DurationMin != 90 || got.Version != 1 || got.Published || got.FirstPublishedAt != nil {
		t.Fatalf("got %+v", got)
	}
	if got.Texts["pl"] != (domain.Translation{Name: "Wesele", Synopsis: "Opis"}) || got.Texts["en"].Name != "The Wedding" {
		t.Fatalf("texts %+v", got.Texts)
	}
}

func TestRepo_GetUnknown(t *testing.T) {
	r, _ := newAdmin(t)
	for _, id := range []string{"00000000-0000-0000-0000-000000000001", "not-a-uuid"} {
		if _, err := r.Get(context.Background(), id); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("Get(%q) err = %v", id, err)
		}
	}
}

func TestRepo_SlugTaken(t *testing.T) {
	r, _ := newAdmin(t)
	mustCreate(t, r, "wesele")
	if _, err := r.Create(context.Background(), in("wesele")); !errors.Is(err, domain.ErrSlugTaken) {
		t.Fatalf("Create err = %v", err)
	}
	other := mustCreate(t, r, "lalka")
	if err := r.Update(context.Background(), other, 1, in("wesele")); !errors.Is(err, domain.ErrSlugTaken) {
		t.Fatalf("Update err = %v", err)
	}
}

func TestRepo_UpdateWithStaleVersion(t *testing.T) {
	r, _ := newAdmin(t)
	ctx := context.Background()
	id := mustCreate(t, r, "wesele")
	changed := in("wesele-nowe")
	changed.Texts = map[string]domain.Translation{"pl": {Name: "Nowe"}}
	if err := r.Update(ctx, id, 1, changed); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, r, id)
	if got.Slug != "wesele-nowe" || got.Version != 2 || len(got.Texts) != 1 || got.Texts["pl"].Name != "Nowe" {
		t.Fatalf("after update %+v", got)
	}
	if err := r.Update(ctx, id, 1, in("stale")); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale Update err = %v", err)
	}
	if got := mustGet(t, r, id); got.Slug != "wesele-nowe" || got.Version != 2 {
		t.Fatalf("stale update changed data: %+v", got)
	}
	if err := r.Update(ctx, "00000000-0000-0000-0000-000000000001", 1, in("x")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown Update err = %v", err)
	}
}

func TestRepo_PublishWritesEventInSameTx(t *testing.T) {
	r, pool := newAdmin(t)
	id := mustCreate(t, r, "wesele")
	if err := r.SetPublished(context.Background(), id, 1, true, "user-1"); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, r, id)
	if !got.Published || got.FirstPublishedAt == nil || got.Version != 2 {
		t.Fatalf("after publish %+v", got)
	}
	ev := events(t, pool)
	want := []event{{Type: "TitlePublished", Payload: map[string]string{"title_id": id, "slug": "wesele", "by_user_id": "user-1"}}}
	if len(ev) != 1 || ev[0].Type != want[0].Type || !mapsEqual(ev[0].Payload, want[0].Payload) {
		t.Fatalf("events = %+v", ev)
	}
}

// The free switch is an edit like publication: it bumps the version and
// refuses a stale one.
func TestAdminRepo_SetFree(t *testing.T) {
	r, _ := newAdmin(t)
	id := mustCreate(t, r, "wesele")
	if got := mustGet(t, r, id); got.FreeForViewers {
		t.Fatal("new title is free")
	}
	if err := r.SetFree(context.Background(), id, 1, true); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, r, id); !got.FreeForViewers || got.Version != 2 {
		t.Fatalf("after SetFree %+v", got)
	}
	if err := r.SetFree(context.Background(), id, 1, false); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale version: %v", err)
	}
	if err := r.SetFree(context.Background(), id, 2, false); err != nil || mustGet(t, r, id).FreeForViewers {
		t.Fatalf("SetFree false: %v", err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestRepo_PublishTwiceSameVersionOneEvent(t *testing.T) {
	r, pool := newAdmin(t)
	id := mustCreate(t, r, "wesele")
	if err := r.SetPublished(context.Background(), id, 1, true, "u"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPublished(context.Background(), id, 1, true, "u"); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("second publish err = %v", err)
	}
	if n := len(events(t, pool)); n != 1 {
		t.Fatalf("events = %d", n)
	}
}

func TestRepo_PublishWhenAlreadyPublishedNoEvent(t *testing.T) {
	r, pool := newAdmin(t)
	id := mustCreate(t, r, "wesele")
	if err := r.SetPublished(context.Background(), id, 1, true, "u"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPublished(context.Background(), id, 2, true, "u"); err != nil {
		t.Fatal(err)
	}
	if n := len(events(t, pool)); n != 1 {
		t.Fatalf("events = %d, want 1 (no state change)", n)
	}
}

func TestRepo_PublisherFailRollsBack(t *testing.T) {
	pool := testdb.New(t)
	r := postgres.NewAdminRepo(pool, failingPublisher{}, time.Now)
	id := mustCreate(t, r, "wesele")
	if err := r.SetPublished(context.Background(), id, 1, true, "u"); err == nil {
		t.Fatal("publish succeeded with a failing bus")
	}
	if got := mustGet(t, r, id); got.Published || got.FirstPublishedAt != nil || got.Version != 1 {
		t.Fatalf("not rolled back: %+v", got)
	}
	if n := len(events(t, pool)); n != 0 {
		t.Fatalf("events = %d", n)
	}
}

func TestRepo_RepublishKeepsFirstPublishedAt(t *testing.T) {
	r, pool := newAdmin(t)
	ctx := context.Background()
	id := mustCreate(t, r, "wesele")
	if err := r.SetPublished(ctx, id, 1, true, "u"); err != nil {
		t.Fatal(err)
	}
	first := *mustGet(t, r, id).FirstPublishedAt
	if err := r.SetPublished(ctx, id, 2, false, "u"); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, r, id)
	if got.Published || got.FirstPublishedAt == nil || !got.FirstPublishedAt.Equal(first) {
		t.Fatalf("after unpublish %+v", got)
	}
	time.Sleep(5 * time.Millisecond)
	if err := r.SetPublished(ctx, id, 3, true, "u"); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, r, id); !got.FirstPublishedAt.Equal(first) {
		t.Fatalf("first_published_at moved: %v -> %v", first, got.FirstPublishedAt)
	}
	var types []string
	for _, e := range events(t, pool) {
		types = append(types, e.Type)
	}
	if want := []string{"TitlePublished", "TitleUnpublished", "TitlePublished"}; !slices.Equal(types, want) {
		t.Fatalf("events = %v", types)
	}
}

func TestRepo_ImagesOrder(t *testing.T) {
	r, _ := newAdmin(t)
	ctx := context.Background()
	id := mustCreate(t, r, "wesele")
	v := 1
	step := func(name string, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		v++
		got := mustGet(t, r, id)
		if !slices.Equal(got.Images, want) || got.Version != v {
			t.Fatalf("%s: images %v version %d, want %v %d", name, got.Images, got.Version, want, v)
		}
	}
	step("add a", r.AddImage(ctx, id, v, "a"), "a")
	step("add b", r.AddImage(ctx, id, v, "b"), "a", "b")
	step("add c", r.AddImage(ctx, id, v, "c"), "a", "b", "c")
	step("c first", r.MoveImageFirst(ctx, id, v, "c"), "c", "a", "b")
	step("remove a", r.RemoveImage(ctx, id, v, "a"), "c", "b")
	step("add d", r.AddImage(ctx, id, v, "d"), "c", "b", "d")
	if err := r.RemoveImage(ctx, id, v, "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("remove missing err = %v", err)
	}
	if err := r.AddImage(ctx, id, v-1, "e"); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale add err = %v", err)
	}
}

func TestRepo_ListAllIncludesDrafts(t *testing.T) {
	r, _ := newAdmin(t)
	ctx := context.Background()
	a := mustCreate(t, r, "a-draft")
	b := mustCreate(t, r, "b-live")
	if err := r.SetPublished(ctx, b, 1, true, "u"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := r.Update(ctx, a, 1, in("a-draft")); err != nil {
		t.Fatal(err)
	}
	list, err := r.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != a || list[1].ID != b || list[0].Published || !list[1].Published || list[0].Texts["pl"].Name != "Wesele" {
		t.Fatalf("list = %+v", list)
	}
}

// The slug lock is enforced on the locked row, not only by the editor's earlier read.
func TestRepo_UpdateRefusesSlugChangeAfterPublication(t *testing.T) {
	r, _ := newAdmin(t)
	ctx := context.Background()
	id := mustCreate(t, r, "wesele")
	if err := r.SetPublished(ctx, id, 1, true, "u"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPublished(ctx, id, 2, false, "u"); err != nil {
		t.Fatal(err)
	}
	if err := r.Update(ctx, id, 3, in("inny")); !errors.Is(err, domain.ErrSlugLocked) {
		t.Fatalf("Update err = %v, want ErrSlugLocked", err)
	}
	if got := mustGet(t, r, id); got.Slug != "wesele" || got.Version != 3 {
		t.Fatalf("after refused update: %+v", got)
	}
	if err := r.Update(ctx, id, 3, in("wesele")); err != nil {
		t.Fatalf("same slug: %v", err)
	}
}

// Two saves of the same version at the same time: exactly one wins.
func TestRepo_ConcurrentUpdatesOneWins(t *testing.T) {
	r, _ := newAdmin(t)
	id := mustCreate(t, r, "wesele")
	const n = 8
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-start
			errs <- r.Update(context.Background(), id, 1, in("wesele"))
		}()
	}
	close(start)
	ok, conflicts := 0, 0
	for i := 0; i < n; i++ {
		switch err := <-errs; {
		case err == nil:
			ok++
		case errors.Is(err, domain.ErrVersionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 || conflicts != n-1 || mustGet(t, r, id).Version != 2 {
		t.Fatalf("ok=%d conflicts=%d", ok, conflicts)
	}
}
