package app_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/akarso/vod/internal/catalog/app"
	"github.com/akarso/vod/internal/catalog/domain"
)

type fakeRepo struct {
	titles      []domain.Title
	collections []domain.Collection
}

func (f fakeRepo) ListPublished(_ context.Context, collection string) ([]domain.Title, error) {
	if collection == "" {
		return f.titles, nil
	}
	var out []domain.Title
	for _, t := range f.titles {
		for _, c := range t.Collections {
			if c.Slug == collection {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func (f fakeRepo) GetPublished(_ context.Context, slug string) (domain.Title, error) {
	for _, t := range f.titles {
		if t.Slug == slug {
			return t, nil
		}
	}
	return domain.Title{}, domain.ErrNotFound
}

func (f fakeRepo) ListCollections(context.Context) ([]domain.Collection, error) {
	return f.collections, nil
}

func (f fakeRepo) ListSitemap(context.Context) ([]domain.SitemapTitle, error) {
	var out []domain.SitemapTitle
	for _, t := range f.titles {
		st := domain.SitemapTitle{Slug: t.Slug}
		for l := range t.Translations {
			st.Locales = append(st.Locales, l)
		}
		out = append(out, st)
	}
	return out, nil
}

func TestService_UnknownCollectionIsNotFound(t *testing.T) {
	s := app.NewService(fakeRepo{collections: []domain.Collection{{Slug: "dramat"}}})
	if _, _, err := s.Titles(context.Background(), "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	titles, active, err := s.Titles(context.Background(), "dramat")
	if err != nil || len(titles) != 0 || active.Slug != "dramat" {
		t.Fatalf("titles=%v active=%v err=%v", titles, active, err)
	}
	if _, active, err := s.Titles(context.Background(), ""); err != nil || active.Slug != "" {
		t.Fatalf("all titles: active=%v err=%v", active, err)
	}
}

func TestService_TitleNotFound(t *testing.T) {
	s := app.NewService(fakeRepo{})
	if _, err := s.Title(context.Background(), "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestService_Sitemap(t *testing.T) {
	s := app.NewService(fakeRepo{titles: []domain.Title{{Slug: "a", Translations: map[string]domain.Translation{"pl": {Name: "A"}}}}})
	got, err := s.Sitemap(context.Background())
	if err != nil || len(got) != 1 || got[0].Slug != "a" || len(got[0].Locales) != 1 {
		t.Fatalf("got %+v err=%v", got, err)
	}
}

func titlesIn(prefix string, n int, cols ...domain.Collection) []domain.Title {
	var out []domain.Title
	for i := range n {
		out = append(out, domain.Title{Slug: fmt.Sprintf("%s-%d", prefix, i), Collections: cols})
	}
	return out
}

func TestHome_RowsPerCollectionCappedAt6(t *testing.T) {
	dramat, komedia := domain.Collection{Slug: "dramat"}, domain.Collection{Slug: "komedia"}
	titles := append(titlesIn("d", 8, dramat), titlesIn("k", 2, komedia)...)
	s := app.NewService(fakeRepo{titles: titles, collections: []domain.Collection{dramat, komedia}})
	h, err := s.Home(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Rows) != 2 || h.Rows[0].Collection == nil || h.Rows[0].Collection.Slug != "dramat" {
		t.Fatalf("rows = %+v", h.Rows)
	}
	if len(h.Rows[0].Titles) != app.HomeRowSize || app.HomeRowSize != 6 || len(h.Rows[1].Titles) != 2 {
		t.Fatalf("row sizes %d, %d", len(h.Rows[0].Titles), len(h.Rows[1].Titles))
	}
}

func TestHome_SkipsCollectionWithoutTitles(t *testing.T) {
	dramat := domain.Collection{Slug: "dramat"}
	s := app.NewService(fakeRepo{titles: titlesIn("d", 2, dramat), collections: []domain.Collection{{Slug: "pusta"}, dramat}})
	h, err := s.Home(context.Background())
	if err != nil || len(h.Rows) != 1 || h.Rows[0].Collection.Slug != "dramat" {
		t.Fatalf("rows = %+v err=%v", h.Rows, err)
	}
}

func TestHome_NoCollectionsGivesAllTitlesRow(t *testing.T) {
	s := app.NewService(fakeRepo{titles: titlesIn("t", 3)})
	h, err := s.Home(context.Background())
	if err != nil || len(h.Rows) != 1 || h.Rows[0].Collection != nil || len(h.Rows[0].Titles) != 3 {
		t.Fatalf("rows = %+v err=%v", h.Rows, err)
	}
}

func TestHome_EmptyCatalog(t *testing.T) {
	h, err := app.NewService(fakeRepo{}).Home(context.Background())
	if err != nil || h.Featured != nil || len(h.Rows) != 0 {
		t.Fatalf("home = %+v err=%v", h, err)
	}
}

func TestHome_FeaturedFollowsDomainRule(t *testing.T) {
	s := app.NewService(fakeRepo{titles: []domain.Title{{Slug: "a"}, {Slug: "b", Images: []string{"b.jpg"}}}})
	h, err := s.Home(context.Background())
	if err != nil || h.Featured == nil || h.Featured.Slug != "b" {
		t.Fatalf("featured = %+v err=%v", h.Featured, err)
	}
}
