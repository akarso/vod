package postgres_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/akarso/vod/internal/catalog/adapters/postgres"
	"github.com/akarso/vod/internal/catalog/adapters/seed"
	"github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
)

const doc = `
contributors:
  - {slug: jan, name: Jan Kowalski}
  - {slug: ewa, name: Ewa Nowak}
collections:
  - {slug: dramat, position: 2, names: {pl: Dramat, en: Drama}}
  - {slug: komedia, position: 1, names: {pl: Komedia}}
  - {slug: puste, position: 3, names: {pl: Puste}}
titles:
  - slug: wesele
    year: 2019
    published: true
    translations: {pl: {name: Wesele, synopsis: Opis}, en: {name: The Wedding}}
    images: [a.jpg, b.jpg]
    credits: [{contributor: ewa, role: actor}, {contributor: jan, role: director}]
    collections: [dramat]
  - slug: lalka
    year: 2021
    published: true
    free_for_viewers: true
    translations: {pl: {name: Lalka}}
    collections: [dramat, komedia]
  - slug: szkic
    published: false
    translations: {pl: {name: Szkic}}
    collections: [puste]
`

func parse(t *testing.T, src string) seed.Doc {
	t.Helper()
	// images need media_dir; reuse validation without files by dropping image check
	d, err := seed.Parse(strings.NewReader(src), seed.Options{DefaultLocale: "pl", Locales: []string{"pl", "en"}, MediaDir: mediaWith(t, "a.jpg", "b.jpg")})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestImportAndRead(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	if err := postgres.Import(ctx, pool, parse(t, doc)); err != nil {
		t.Fatal(err)
	}
	repo := postgres.NewRepo(pool)

	titles, err := repo.ListPublished(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 2 || titles[0].Slug != "lalka" || titles[1].Slug != "wesele" {
		t.Fatalf("published list (year desc, no drafts) = %+v", titles)
	}
	w, err := repo.GetPublished(ctx, "wesele")
	if err != nil {
		t.Fatal(err)
	}
	if w.Year != 2019 || w.Translations["en"].Name != "The Wedding" || w.Translations["pl"].Synopsis != "Opis" {
		t.Fatalf("title = %+v", w)
	}
	if len(w.Images) != 2 || w.Images[0] != "a.jpg" {
		t.Fatalf("images = %v", w.Images)
	}
	if len(w.Credits) != 2 || w.Credits[0].Name != "Ewa Nowak" || w.Credits[0].Role != "actor" {
		t.Fatalf("credits keep seed order: %+v", w.Credits)
	}
	if len(w.Collections) != 1 || w.Collections[0].Names["en"] != "Drama" {
		t.Fatalf("collections = %+v", w.Collections)
	}
	if _, err := repo.GetPublished(ctx, "szkic"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("draft must be not found, got %v", err)
	}
	if _, err := repo.GetPublished(ctx, "nie-ma"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown must be not found, got %v", err)
	}
	cols, err := repo.ListCollections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != 2 || cols[0].Slug != "komedia" || cols[1].Slug != "dramat" {
		t.Fatalf("collections with published titles, by position: %+v", cols)
	}
	inDrama, err := repo.ListPublished(ctx, "dramat")
	if err != nil || len(inDrama) != 2 {
		t.Fatalf("dramat = %+v err=%v", inDrama, err)
	}
}

func TestImportIsIdempotentAndReplacesChildren(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	d := parse(t, doc)
	for i := 0; i < 2; i++ {
		if err := postgres.Import(ctx, pool, d); err != nil {
			t.Fatal(err)
		}
	}
	repo := postgres.NewRepo(pool)
	w, err := repo.GetPublished(ctx, "wesele")
	if err != nil || len(w.Images) != 2 || len(w.Credits) != 2 || len(w.Collections) != 1 {
		t.Fatalf("duplicated after re-import: %+v err=%v", w, err)
	}
	// unpublish + drop an image
	changed := strings.Replace(strings.Replace(doc, "images: [a.jpg, b.jpg]", "images: [b.jpg]", 1), "slug: lalka\n    year: 2021\n    published: true", "slug: lalka\n    year: 2021\n    published: false", 1)
	if err := postgres.Import(ctx, pool, parse(t, changed)); err != nil {
		t.Fatal(err)
	}
	w, _ = repo.GetPublished(ctx, "wesele")
	if len(w.Images) != 1 || w.Images[0] != "b.jpg" {
		t.Fatalf("images not replaced: %v", w.Images)
	}
	// publication of an existing title belongs to the admin panel, not the file
	if _, err := repo.GetPublished(ctx, "lalka"); err != nil {
		t.Fatalf("re-import with published: false unpublished an existing title: %v", err)
	}
}

func TestImport_KeepsPublishedOfExistingTitle(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	if err := postgres.Import(ctx, pool, parse(t, doc)); err != nil {
		t.Fatal(err)
	}
	admin := postgres.NewAdminRepo(pool, nopPublisher{}, time.Now)
	list, err := admin.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var w domain.AdminTitle
	for _, x := range list {
		if x.Slug == "wesele" {
			w = x
		}
		if x.Slug == "szkic" && (x.Published || x.FirstPublishedAt != nil) {
			t.Fatalf("draft from file: %+v", x)
		}
	}
	if !w.Published || w.FirstPublishedAt == nil {
		t.Fatalf("new published title from file: %+v", w)
	}
	if err := admin.SetPublished(ctx, w.ID, w.Version, false, "u"); err != nil {
		t.Fatal(err)
	}
	before, _ := admin.Get(ctx, w.ID)
	// forced, so the import does write this panel-edited title; publication still stays
	if _, err := postgres.ImportWith(ctx, pool, parse(t, doc), postgres.ImportOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	after, _ := admin.Get(ctx, w.ID)
	if after.Published || after.Version <= before.Version {
		t.Fatalf("after re-import: published=%v version %d -> %d", after.Published, before.Version, after.Version)
	}
}

// The file sets the free switch of a new title only: the panel owns it after.
func TestImport_FreeOnInsertOnly(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	if err := postgres.Import(ctx, pool, parse(t, doc)); err != nil {
		t.Fatal(err)
	}
	admin := postgres.NewAdminRepo(pool, nopPublisher{}, time.Now)
	byslug := func() map[string]domain.AdminTitle {
		list, err := admin.ListAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]domain.AdminTitle{}
		for _, x := range list {
			m[x.Slug] = x
		}
		return m
	}
	m := byslug()
	if !m["lalka"].FreeForViewers || m["wesele"].FreeForViewers {
		t.Fatalf("from file: lalka %v, wesele %v", m["lalka"].FreeForViewers, m["wesele"].FreeForViewers)
	}
	if err := admin.SetFree(ctx, m["lalka"].ID, m["lalka"].Version, false); err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.ImportWith(ctx, pool, parse(t, doc), postgres.ImportOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if byslug()["lalka"].FreeForViewers {
		t.Fatal("re-import overwrote the switch set in the panel")
	}
}

// nopPublisher accepts every event without storing it.
type nopPublisher struct{}

func (nopPublisher) Publish(context.Context, pgx.Tx, eventbus.Event) error { return nil }

func TestImportIsAtomic(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	d := parse(t, doc)
	// Violates the DB constraint (empty path) after earlier rows were written.
	d.Titles[len(d.Titles)-1].Images = []string{""}
	if err := postgres.Import(ctx, pool, d); err == nil {
		t.Fatal("want error")
	}
	titles, err := postgres.NewRepo(pool).ListPublished(ctx, "")
	if err != nil || len(titles) != 0 {
		t.Fatalf("failed import left data: %+v err=%v", titles, err)
	}
}

func TestListSitemap(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	if err := postgres.Import(ctx, pool, parse(t, doc)); err != nil {
		t.Fatal(err)
	}
	got, err := postgres.NewRepo(pool).ListSitemap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Slug != "lalka" || got[1].Slug != "wesele" {
		t.Fatalf("published only, by slug: %+v", got)
	}
	if len(got[0].Locales) != 1 || got[0].Locales[0] != "pl" || len(got[1].Locales) != 2 {
		t.Fatalf("locales: %+v", got)
	}
}

// A title changed in the panel is the panel's: a re-import leaves it alone, unless forced.
func TestImport_SkipsTitlesEditedInPanel(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	if _, err := postgres.ImportWith(ctx, pool, parse(t, doc), postgres.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	admin := postgres.NewAdminRepo(pool, nopPublisher{}, time.Now)
	w := adminBySlug(t, admin, "wesele")
	edit := domain.TitleInput{Slug: "wesele", Year: 2019, Texts: map[string]domain.Translation{"pl": {Name: "Wesele (panel)"}}}
	if err := admin.Update(ctx, w.ID, w.Version, edit); err != nil {
		t.Fatal(err)
	}
	if err := admin.AddImage(ctx, w.ID, w.Version+1, "titles/wesele/p.jpg"); err != nil {
		t.Fatal(err)
	}

	res, err := postgres.ImportWith(ctx, pool, parse(t, doc), postgres.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "wesele" || len(res.DroppedPanelImages) != 0 {
		t.Fatalf("result = %+v", res)
	}
	got := adminBySlug(t, admin, "wesele")
	if got.Texts["pl"].Name != "Wesele (panel)" || len(got.Images) != 3 || got.Images[2] != "titles/wesele/p.jpg" {
		t.Fatalf("panel work lost: %+v", got)
	}
	if lalka := adminBySlug(t, admin, "lalka"); lalka.Texts["pl"].Name != "Lalka" {
		t.Fatalf("untouched title not imported: %+v", lalka)
	}

	res, err = postgres.ImportWith(ctx, pool, parse(t, doc), postgres.ImportOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skipped) != 0 || len(res.DroppedPanelImages) != 1 || res.DroppedPanelImages[0] != "titles/wesele/p.jpg" {
		t.Fatalf("forced result = %+v", res)
	}
	if got := adminBySlug(t, admin, "wesele"); got.Texts["pl"].Name != "Wesele" || len(got.Images) != 2 {
		t.Fatalf("force did not overwrite: %+v", got)
	}
}

func adminBySlug(t *testing.T, r *postgres.AdminRepo, slug string) domain.AdminTitle {
	t.Helper()
	list, err := r.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.Slug == slug {
			return x
		}
	}
	t.Fatalf("no title %q", slug)
	return domain.AdminTitle{}
}
