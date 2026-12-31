package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/catalog/adapters/postgres/gen"
	"github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/eventbus"
)

// Event types published by the admin panel.
const (
	EventTitlePublished   = "TitlePublished"
	EventTitleUnpublished = "TitleUnpublished"
)

// Publisher stores an event in the caller's transaction (eventbus.Bus).
type Publisher interface {
	Publish(ctx context.Context, tx pgx.Tx, e eventbus.Event) error
}

// AdminRepo implements app.AdminRepository.
type AdminRepo struct {
	pool *pgxpool.Pool
	pub  Publisher
	now  func() time.Time
}

func NewAdminRepo(pool *pgxpool.Pool, pub Publisher, now func() time.Time) *AdminRepo {
	return &AdminRepo{pool: pool, pub: pub, now: now}
}

type adminRow struct {
	id                uuid.UUID
	slug              string
	year, durationMin int32
	published         bool
	firstPublished    pgtype.Timestamptz
	version           int32
	updatedAt         time.Time
	free              bool
}

func (r *AdminRepo) ListAll(ctx context.Context) ([]domain.AdminTitle, error) {
	res, err := gen.New(r.pool).AdminListTitles(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]adminRow, len(res))
	for i, x := range res {
		rows[i] = adminRow{x.ID, x.Slug, x.Year, x.DurationMin, x.Published, x.FirstPublishedAt, x.Version, x.UpdatedAt, x.FreeForViewers}
	}
	return r.hydrate(ctx, rows)
}

func (r *AdminRepo) Get(ctx context.Context, id string) (domain.AdminTitle, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return domain.AdminTitle{}, domain.ErrNotFound
	}
	x, err := gen.New(r.pool).AdminGetTitle(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.AdminTitle{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.AdminTitle{}, err
	}
	ts, err := r.hydrate(ctx, []adminRow{{x.ID, x.Slug, x.Year, x.DurationMin, x.Published, x.FirstPublishedAt, x.Version, x.UpdatedAt, x.FreeForViewers}})
	if err != nil {
		return domain.AdminTitle{}, err
	}
	return ts[0], nil
}

func (r *AdminRepo) hydrate(ctx context.Context, rows []adminRow) ([]domain.AdminTitle, error) {
	q := gen.New(r.pool)
	ids := make([]uuid.UUID, len(rows))
	out := make([]domain.AdminTitle, len(rows))
	byID := map[uuid.UUID]*domain.AdminTitle{}
	for i, x := range rows {
		ids[i] = x.id
		out[i] = domain.AdminTitle{
			ID: x.id.String(), Slug: x.slug, Year: int(x.year), DurationMin: int(x.durationMin),
			Published: x.published, FreeForViewers: x.free, Version: int(x.version), UpdatedAt: x.updatedAt,
			Texts: map[string]domain.Translation{},
		}
		if x.firstPublished.Valid {
			t := x.firstPublished.Time
			out[i].FirstPublishedAt = &t
		}
		byID[x.id] = &out[i]
	}
	trs, err := q.TitleTranslations(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, tr := range trs {
		byID[tr.TitleID].Texts[tr.Locale] = domain.Translation{Name: tr.Name, Synopsis: tr.Synopsis}
	}
	imgs, err := q.TitleImages(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, im := range imgs {
		byID[im.TitleID].Images = append(byID[im.TitleID].Images, im.Path)
	}
	return out, nil
}

func isUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

func writeTexts(ctx context.Context, q *gen.Queries, id uuid.UUID, texts map[string]domain.Translation) error {
	if err := q.DeleteTitleTranslations(ctx, id); err != nil {
		return err
	}
	for loc, tr := range texts {
		if err := q.InsertTitleTranslation(ctx, gen.InsertTitleTranslationParams{TitleID: id, Locale: loc, Name: tr.Name, Synopsis: tr.Synopsis}); err != nil {
			return err
		}
	}
	return nil
}

func (r *AdminRepo) Create(ctx context.Context, in domain.TitleInput) (string, error) {
	id := uuid.New()
	err := db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		if err := q.AdminInsertTitle(ctx, gen.AdminInsertTitleParams{ID: id, Slug: in.Slug, Year: int32(in.Year), DurationMin: int32(in.DurationMin)}); err != nil {
			return err
		}
		return writeTexts(ctx, q, id, in.Texts)
	})
	if isUniqueViolation(err) {
		return "", domain.ErrSlugTaken
	}
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// change locks the title, checks its version, runs fn and bumps the version, in one tx.
func (r *AdminRepo) change(ctx context.Context, id string, version int, fn func(tx pgx.Tx, q *gen.Queries, uid uuid.UUID, cur gen.AdminLockTitleRow) error) error {
	uid, err := uuid.Parse(id)
	if err != nil {
		return domain.ErrNotFound
	}
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		cur, err := q.AdminLockTitle(ctx, uid)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if int(cur.Version) != version {
			return domain.ErrVersionConflict
		}
		if err := fn(tx, q, uid, cur); err != nil {
			return err
		}
		return q.AdminBumpVersion(ctx, uid)
	})
}

func (r *AdminRepo) Update(ctx context.Context, id string, version int, in domain.TitleInput) error {
	err := r.change(ctx, id, version, func(_ pgx.Tx, q *gen.Queries, uid uuid.UUID, cur gen.AdminLockTitleRow) error {
		if cur.SlugLocked && in.Slug != cur.Slug {
			return domain.ErrSlugLocked
		}
		if err := q.AdminUpdateTitle(ctx, gen.AdminUpdateTitleParams{ID: uid, Slug: in.Slug, Year: int32(in.Year), DurationMin: int32(in.DurationMin)}); err != nil {
			return err
		}
		return writeTexts(ctx, q, uid, in.Texts)
	})
	if isUniqueViolation(err) {
		return domain.ErrSlugTaken
	}
	return err
}

// SetFree sets the free-for-viewers switch. No event: nothing reacts to it.
func (r *AdminRepo) SetFree(ctx context.Context, id string, version int, free bool) error {
	return r.change(ctx, id, version, func(_ pgx.Tx, q *gen.Queries, uid uuid.UUID, _ gen.AdminLockTitleRow) error {
		return q.AdminSetFree(ctx, gen.AdminSetFreeParams{ID: uid, Free: free})
	})
}

// SetPublished changes publication; an event is stored only when the state changes.
func (r *AdminRepo) SetPublished(ctx context.Context, id string, version int, published bool, byUserID string) error {
	return r.change(ctx, id, version, func(tx pgx.Tx, q *gen.Queries, uid uuid.UUID, cur gen.AdminLockTitleRow) error {
		if err := q.AdminSetPublished(ctx, gen.AdminSetPublishedParams{ID: uid, Published: published}); err != nil {
			return err
		}
		if cur.Published == published {
			return nil
		}
		typ := EventTitleUnpublished
		if published {
			typ = EventTitlePublished
		}
		payload, err := json.Marshal(map[string]string{"title_id": uid.String(), "slug": cur.Slug, "by_user_id": byUserID})
		if err != nil {
			return err
		}
		if err := r.pub.Publish(ctx, tx, eventbus.Event{Type: typ, Payload: payload, OccurredAt: r.now()}); err != nil {
			return fmt.Errorf("publish %s: %w", typ, err)
		}
		return nil
	})
}

// rewriteImages replaces the title's images with edit(current paths).
func (r *AdminRepo) rewriteImages(ctx context.Context, id string, version int, edit func([]string) ([]string, error)) error {
	return r.change(ctx, id, version, func(_ pgx.Tx, q *gen.Queries, uid uuid.UUID, _ gen.AdminLockTitleRow) error {
		cur, err := q.AdminTitleImagePaths(ctx, uid)
		if err != nil {
			return err
		}
		next, err := edit(cur)
		if err != nil {
			return err
		}
		if err := q.DeleteTitleImages(ctx, uid); err != nil {
			return err
		}
		for i, p := range next {
			if err := q.InsertTitleImage(ctx, gen.InsertTitleImageParams{TitleID: uid, Position: int32(i), Path: p}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *AdminRepo) AddImage(ctx context.Context, id string, version int, path string) error {
	return r.rewriteImages(ctx, id, version, func(cur []string) ([]string, error) {
		return append(cur, path), nil
	})
}

func (r *AdminRepo) MoveImageFirst(ctx context.Context, id string, version int, path string) error {
	return r.rewriteImages(ctx, id, version, func(cur []string) ([]string, error) {
		i := slices.Index(cur, path)
		if i < 0 {
			return nil, domain.ErrNotFound
		}
		return append([]string{path}, slices.Delete(cur, i, i+1)...), nil
	})
}

func (r *AdminRepo) RemoveImage(ctx context.Context, id string, version int, path string) error {
	return r.rewriteImages(ctx, id, version, func(cur []string) ([]string, error) {
		i := slices.Index(cur, path)
		if i < 0 {
			return nil, domain.ErrNotFound
		}
		return slices.Delete(cur, i, i+1), nil
	})
}
