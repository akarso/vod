package app_test

import (
	"context"
	"errors"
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
