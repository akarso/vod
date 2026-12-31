// Package postgres is the catalog's PostgreSQL adapter: read repository and seed import.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/catalog/adapters/postgres/gen"
	"github.com/akarso/vod/internal/catalog/adapters/seed"
	"github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/db"
)

// Repo implements app.Repository.
type Repo struct{ q *gen.Queries }

func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{q: gen.New(pool)} }

type titleRow struct {
	id          uuid.UUID
	slug, kind  string
	year, durMn int
}

func (r *Repo) ListPublished(ctx context.Context, collection string) ([]domain.Title, error) {
	var rows []titleRow
	if collection == "" {
		res, err := r.q.ListPublishedTitles(ctx)
		if err != nil {
			return nil, err
		}
		for _, x := range res {
			rows = append(rows, titleRow{x.ID, x.Slug, x.Kind, int(x.Year), int(x.DurationMin)})
		}
	} else {
		res, err := r.q.ListPublishedTitlesByCollection(ctx, collection)
		if err != nil {
			return nil, err
		}
		for _, x := range res {
			rows = append(rows, titleRow{x.ID, x.Slug, x.Kind, int(x.Year), int(x.DurationMin)})
		}
	}
	return r.hydrate(ctx, rows)
}

func (r *Repo) GetPublished(ctx context.Context, slug string) (domain.Title, error) {
	x, err := r.q.GetPublishedTitle(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Title{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Title{}, err
	}
	ts, err := r.hydrate(ctx, []titleRow{{x.ID, x.Slug, x.Kind, int(x.Year), int(x.DurationMin)}})
	if err != nil {
		return domain.Title{}, err
	}
	return ts[0], nil
}

func (r *Repo) ListCollections(ctx context.Context) ([]domain.Collection, error) {
	rows, err := r.q.ListCollectionsWithPublished(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, c := range rows {
		ids[i] = c.ID
	}
	names, err := r.collectionNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Collection, len(rows))
	for i, c := range rows {
		out[i] = domain.Collection{Slug: c.Slug, Names: names[c.ID]}
	}
	return out, nil
}

func (r *Repo) ListSitemap(ctx context.Context) ([]domain.SitemapTitle, error) {
	rows, err := r.q.ListSitemapTitles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SitemapTitle, len(rows))
	for i, x := range rows {
		out[i] = domain.SitemapTitle{Slug: x.Slug, Locales: x.Locales}
	}
	return out, nil
}

func (r *Repo) collectionNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
	rows, err := r.q.CollectionTranslations(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]map[string]string{}
	for _, x := range rows {
		if out[x.CollectionID] == nil {
			out[x.CollectionID] = map[string]string{}
		}
		out[x.CollectionID][x.Locale] = x.Name
	}
	return out, nil
}

// hydrate loads the child rows of all titles with one query per kind.
func (r *Repo) hydrate(ctx context.Context, rows []titleRow) ([]domain.Title, error) {
	ids := make([]uuid.UUID, len(rows))
	byID := make(map[uuid.UUID]*domain.Title, len(rows))
	out := make([]domain.Title, len(rows))
	for i, x := range rows {
		ids[i] = x.id
		out[i] = domain.Title{Slug: x.slug, Kind: x.kind, Year: x.year, DurationMin: x.durMn, Translations: map[string]domain.Translation{}}
		byID[x.id] = &out[i]
	}
	if len(ids) == 0 {
		return out, nil
	}
	trs, err := r.q.TitleTranslations(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, x := range trs {
		byID[x.TitleID].Translations[x.Locale] = domain.Translation{Name: x.Name, Synopsis: x.Synopsis}
	}
	imgs, err := r.q.TitleImages(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, x := range imgs {
		byID[x.TitleID].Images = append(byID[x.TitleID].Images, x.Path)
	}
	crs, err := r.q.TitleCredits(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, x := range crs {
		byID[x.TitleID].Credits = append(byID[x.TitleID].Credits, domain.Credit{Name: x.Name, Role: x.Role})
	}
	cols, err := r.q.TitleCollections(ctx, ids)
	if err != nil {
		return nil, err
	}
	colIDs := make([]uuid.UUID, 0, len(cols))
	for _, c := range cols {
		colIDs = append(colIDs, c.CollectionID)
	}
	names, err := r.collectionNames(ctx, colIDs)
	if err != nil {
		return nil, err
	}
	for _, c := range cols {
		byID[c.TitleID].Collections = append(byID[c.TitleID].Collections, domain.Collection{Slug: c.Slug, Names: names[c.CollectionID]})
	}
	return out, nil
}

// ImportOptions control media:import.
type ImportOptions struct {
	// Force overwrites titles changed in the admin panel too.
	Force bool
}

// ImportResult says what the import left out or unlinked.
type ImportResult struct {
	Skipped            []string // slugs of titles changed in the panel, left alone (no Force)
	DroppedPanelImages []string // panel uploads (titles/…) no longer linked after a forced import
}

// Import is ImportWith without options.
func Import(ctx context.Context, pool *pgxpool.Pool, d seed.Doc) error {
	_, err := ImportWith(ctx, pool, d, ImportOptions{})
	return err
}

// ImportWith writes a validated seed document in one transaction. It is idempotent:
// titles, contributors and collections are upserted by slug, and the children of every
// title and collection in the document (translations, images, credits, membership)
// are replaced. Records absent from the document are left alone, except that the
// membership of the collections it defines is rebuilt from it. A title changed in the
// admin panel keeps its data (only its collection membership follows the file) unless
// opts.Force; publication of an existing title is never changed.
func ImportWith(ctx context.Context, pool *pgxpool.Pool, d seed.Doc, opts ImportOptions) (ImportResult, error) {
	var res ImportResult
	err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		res = ImportResult{}
		q := gen.New(tx)
		contributors := map[string]uuid.UUID{}
		for _, c := range d.Contributors {
			id, err := q.UpsertContributor(ctx, gen.UpsertContributorParams{ID: uuid.New(), Slug: c.Slug, Name: c.Name})
			if err != nil {
				return fmt.Errorf("import contributor %s: %w", c.Slug, err)
			}
			contributors[c.Slug] = id
		}
		collections := map[string]uuid.UUID{}
		for _, c := range d.Collections {
			id, err := q.UpsertCollection(ctx, gen.UpsertCollectionParams{ID: uuid.New(), Slug: c.Slug, Position: int32(c.Position)})
			if err != nil {
				return fmt.Errorf("import collection %s: %w", c.Slug, err)
			}
			collections[c.Slug] = id
			if err := q.DeleteCollectionTranslations(ctx, id); err != nil {
				return err
			}
			if err := q.DeleteCollectionTitles(ctx, id); err != nil {
				return err
			}
			for loc, name := range c.Names {
				if err := q.InsertCollectionTranslation(ctx, gen.InsertCollectionTranslationParams{CollectionID: id, Locale: loc, Name: name}); err != nil {
					return err
				}
			}
		}
		for pos, t := range d.Titles {
			kind := t.Kind
			if kind == "" {
				kind = "performance"
			}
			state, err := q.ImportTitleState(ctx, t.Slug)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
			case err != nil:
				return fmt.Errorf("import title %s: %w", t.Slug, err)
			case state.PanelEdited && !opts.Force:
				res.Skipped = append(res.Skipped, t.Slug)
				for _, cs := range t.Collections {
					if err := q.InsertCollectionTitle(ctx, gen.InsertCollectionTitleParams{CollectionID: collections[cs], TitleID: state.ID, Position: int32(pos)}); err != nil {
						return err
					}
				}
				continue
			default:
				old, err := q.AdminTitleImagePaths(ctx, state.ID)
				if err != nil {
					return err
				}
				for _, p := range old {
					if strings.HasPrefix(p, "titles/") { // the file never lists titles/ (seed rule)
						res.DroppedPanelImages = append(res.DroppedPanelImages, p)
					}
				}
			}
			id, err := q.UpsertTitle(ctx, gen.UpsertTitleParams{ID: uuid.New(), Slug: t.Slug, Kind: kind, Year: int32(t.Year), DurationMin: int32(t.DurationMin), Published: t.Published, FreeForViewers: t.FreeForViewers})
			if err != nil {
				return fmt.Errorf("import title %s: %w", t.Slug, err)
			}
			for _, del := range []func(context.Context, uuid.UUID) error{q.DeleteTitleTranslations, q.DeleteTitleImages, q.DeleteTitleContributors} {
				if err := del(ctx, id); err != nil {
					return err
				}
			}
			for loc, tr := range t.Translations {
				if err := q.InsertTitleTranslation(ctx, gen.InsertTitleTranslationParams{TitleID: id, Locale: loc, Name: tr.Name, Synopsis: tr.Synopsis}); err != nil {
					return err
				}
			}
			for i, p := range t.Images {
				if err := q.InsertTitleImage(ctx, gen.InsertTitleImageParams{TitleID: id, Position: int32(i), Path: p}); err != nil {
					return fmt.Errorf("import title %s: image %q: %w", t.Slug, p, err)
				}
			}
			for i, c := range t.Credits {
				if err := q.InsertTitleContributor(ctx, gen.InsertTitleContributorParams{TitleID: id, ContributorID: contributors[c.Contributor], Role: c.Role, Position: int32(i)}); err != nil {
					return err
				}
			}
			for _, cs := range t.Collections {
				if err := q.InsertCollectionTitle(ctx, gen.InsertCollectionTitleParams{CollectionID: collections[cs], TitleID: id, Position: int32(pos)}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return res, err
}
