package app

import (
	"context"

	"github.com/akarso/vod/internal/catalog/domain"
)

// HomeRowSize is the most titles a home page row shows.
const HomeRowSize = 6

// Home is what the home page shows: a featured title and rows of titles.
type Home struct {
	Featured *domain.Title // nil when the catalog is empty
	Rows     []HomeRow
}

// HomeRow is one row of the home page.
type HomeRow struct {
	Collection *domain.Collection // nil = all titles
	Titles     []domain.Title
}

// Home builds the home page: one row per collection (in collection order, empty ones
// skipped); without any such row, a single row of all titles.
func (s *Service) Home(ctx context.Context) (Home, error) {
	all, err := s.repo.ListPublished(ctx, "")
	if err != nil {
		return Home{}, err
	}
	var h Home
	if t, ok := domain.Featured(all); ok {
		h.Featured = &t
	}
	cols, err := s.repo.ListCollections(ctx)
	if err != nil {
		return Home{}, err
	}
	for _, c := range cols {
		titles, err := s.repo.ListPublished(ctx, c.Slug)
		if err != nil {
			return Home{}, err
		}
		if len(titles) == 0 {
			continue
		}
		h.Rows = append(h.Rows, HomeRow{Collection: &c, Titles: firstN(titles)})
	}
	if len(h.Rows) == 0 && len(all) > 0 {
		h.Rows = []HomeRow{{Titles: firstN(all)}}
	}
	return h, nil
}

func firstN(t []domain.Title) []domain.Title {
	if len(t) > HomeRowSize {
		return t[:HomeRowSize]
	}
	return t
}
