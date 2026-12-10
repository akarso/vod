// Package app holds the catalog use cases.
package app

import (
	"context"

	"github.com/akarso/vod/internal/catalog/domain"
)

// Repository is the read side the use cases need. Only published titles are visible.
type Repository interface {
	ListPublished(ctx context.Context, collectionSlug string) ([]domain.Title, error)
	GetPublished(ctx context.Context, slug string) (domain.Title, error)
	// ListCollections returns collections that contain at least one published title.
	ListCollections(ctx context.Context) ([]domain.Collection, error)
	// ListSitemap returns slugs and translated locales of published titles, nothing else.
	ListSitemap(ctx context.Context) ([]domain.SitemapTitle, error)
}

// Service is the public catalog.
type Service struct{ repo Repository }

func NewService(r Repository) *Service { return &Service{repo: r} }

// Titles lists published titles, optionally of one collection. An unknown (or empty
// of published titles) collection slug is domain.ErrNotFound.
func (s *Service) Titles(ctx context.Context, collection string) ([]domain.Title, domain.Collection, error) {
	var active domain.Collection
	if collection != "" {
		cols, err := s.repo.ListCollections(ctx)
		if err != nil {
			return nil, active, err
		}
		found := false
		for _, c := range cols {
			if c.Slug == collection {
				active, found = c, true
				break
			}
		}
		if !found {
			return nil, active, domain.ErrNotFound
		}
	}
	titles, err := s.repo.ListPublished(ctx, collection)
	return titles, active, err
}

// Title returns one published title.
func (s *Service) Title(ctx context.Context, slug string) (domain.Title, error) {
	return s.repo.GetPublished(ctx, slug)
}

// Collections lists collections that have published titles.
func (s *Service) Collections(ctx context.Context) ([]domain.Collection, error) {
	return s.repo.ListCollections(ctx)
}

// Sitemap lists published titles in the cheapest form (no images, credits or texts).
func (s *Service) Sitemap(ctx context.Context) ([]domain.SitemapTitle, error) {
	return s.repo.ListSitemap(ctx)
}
