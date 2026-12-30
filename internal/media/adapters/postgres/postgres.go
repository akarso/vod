// Package postgres stores media assets.
package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/media/adapters/postgres/gen"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/eventbus"
)

// EventAssetUploaded is stored with every new asset row. Its payload is
// {"asset_id","title_id","size_bytes","by_user_id"}.
const EventAssetUploaded = "AssetUploaded"

// Publisher stores an event in the caller's transaction (eventbus.Bus).
type Publisher interface {
	Publish(ctx context.Context, tx pgx.Tx, e eventbus.Event) error
}

// Repo implements app.Repository.
type Repo struct {
	pool *pgxpool.Pool
	pub  Publisher
	now  func() time.Time
}

func NewRepo(pool *pgxpool.Pool, pub Publisher, now func() time.Time) *Repo {
	return &Repo{pool: pool, pub: pub, now: now}
}

func (r *Repo) Insert(ctx context.Context, a domain.Asset) (bool, []domain.Asset, error) {
	return r.insert(ctx, a, "")
}

// InsertCopy is Insert, and copies the subtitles of asset subtitlesFrom to
// the new asset in the same transaction (a re-encode of the same material).
func (r *Repo) InsertCopy(ctx context.Context, a domain.Asset, subtitlesFrom string) (bool, []domain.Asset, error) {
	from, err := uuid.Parse(subtitlesFrom)
	if err != nil {
		return false, nil, fmt.Errorf("subtitles from: %w", err)
	}
	return r.insert(ctx, a, from.String())
}

func (r *Repo) insert(ctx context.Context, a domain.Asset, subtitlesFrom string) (bool, []domain.Asset, error) {
	id, err := uuid.Parse(a.ID)
	if err != nil {
		return false, nil, fmt.Errorf("asset id: %w", err)
	}
	title, err := uuid.Parse(a.TitleID)
	if err != nil {
		return false, nil, fmt.Errorf("title id: %w", err)
	}
	var by pgtype.UUID
	if a.UploadedBy != "" {
		u, err := uuid.Parse(a.UploadedBy)
		if err != nil {
			return false, nil, fmt.Errorf("uploaded by: %w", err)
		}
		by = pgtype.UUID{Bytes: u, Valid: true}
	}
	var inserted bool
	var superseded []domain.Asset
	err = db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		// The title, then its assets, then jobs: the order Jobs.Ready takes.
		if err := q.LockTitle(ctx, title); err != nil {
			return err
		}
		ids, err := q.InsertAsset(ctx, gen.InsertAssetParams{
			ID: id, TitleID: title, State: string(a.State), OriginalKey: a.OriginalKey,
			OriginalName: a.OriginalName, SizeBytes: a.SizeBytes, UploadID: a.UploadID,
			UploadedBy: by, CreatedAt: a.CreatedAt,
		})
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		old, err := q.SupersedeOthers(ctx, gen.SupersedeOthersParams{TitleID: title, ID: id})
		if err != nil {
			return err
		}
		if err := r.enqueue(ctx, tx, id, title, by, old); err != nil {
			return err
		}
		if subtitlesFrom != "" {
			n, err := q.CopySubtitlesFrom(ctx, gen.CopySubtitlesFromParams{ToID: id, By: by, FromID: uuid.MustParse(subtitlesFrom)})
			if err != nil {
				return err
			}
			if n > 0 {
				if err := q.BumpSubtitlesRev(ctx, id); err != nil {
					return err
				}
			}
		}
		payload, err := json.Marshal(map[string]any{
			"asset_id": a.ID, "title_id": a.TitleID, "size_bytes": a.SizeBytes, "by_user_id": a.UploadedBy,
		})
		if err != nil {
			return err
		}
		if err := r.pub.Publish(ctx, tx, eventbus.Event{Type: EventAssetUploaded, Payload: payload, OccurredAt: r.now()}); err != nil {
			return fmt.Errorf("publish %s: %w", EventAssetUploaded, err)
		}
		inserted = true
		superseded = make([]domain.Asset, len(old))
		for i, o := range old {
			superseded[i] = toDomain(o)
		}
		return nil
	})
	if err != nil {
		return false, nil, err
	}
	return inserted, superseded, nil
}

func (r *Repo) Current(ctx context.Context, titleID string) (*domain.Asset, error) {
	id, err := uuid.Parse(titleID)
	if err != nil {
		return nil, nil
	}
	rows, err := gen.New(r.pool).CurrentAsset(ctx, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	a := toDomain(rows[0])
	return &a, nil
}

// Playing is the title's ready asset, or nil.
func (r *Repo) Playing(ctx context.Context, titleID string) (*domain.Asset, error) {
	id, err := uuid.Parse(titleID)
	if err != nil {
		return nil, nil
	}
	rows, err := gen.New(r.pool).PlayingAsset(ctx, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	a := toDomain(rows[0])
	return &a, nil
}

func (r *Repo) KnownKeys(ctx context.Context, keys []string) (map[string]bool, error) {
	got, err := gen.New(r.pool).KnownKeys(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(got))
	for _, k := range got {
		out[k] = true
	}
	return out, nil
}

// SavedSize is the size of the asset stored from upload uploadID, if any.
func (r *Repo) SavedSize(ctx context.Context, uploadID string) (int64, bool, error) {
	rows, err := gen.New(r.pool).SavedSize(ctx, uploadID)
	if err != nil || len(rows) == 0 {
		return 0, false, err
	}
	return rows[0], true, nil
}

func toDomain(a gen.Asset) domain.Asset {
	out := domain.Asset{
		ID: a.ID.String(), TitleID: a.TitleID.String(), State: domain.AssetState(a.State),
		OriginalKey: a.OriginalKey, OriginalName: a.OriginalName, SizeBytes: a.SizeBytes,
		UploadID: a.UploadID, CreatedAt: a.CreatedAt,
	}
	if a.UploadedBy.Valid {
		out.UploadedBy = uuid.UUID(a.UploadedBy.Bytes).String()
	}
	out.DurationMS = a.DurationMs.Int64
	out.Width, out.Height = int(a.Width.Int32), int(a.Height.Int32)
	out.HasAudio = a.HasAudio.Bool
	return out
}

// Titles implements app.Titles with one read of the catalog's titles table.
type Titles struct{ pool *pgxpool.Pool }

func NewTitles(pool *pgxpool.Pool) Titles { return Titles{pool: pool} }

// Exists reports whether a title with id exists; an id that is not a
// uuid names no title.
func (t Titles) Exists(ctx context.Context, id string) (bool, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return false, nil
	}
	return gen.New(t.pool).TitleExists(ctx, uid)
}

// TitleBySlug is the id of the title with slug, or "".
func (r *Repo) TitleBySlug(ctx context.Context, slug string) (string, error) {
	rows, err := gen.New(r.pool).TitleIDBySlug(ctx, slug)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0].String(), nil
}

// PlayingTitles are the titles with a ready recording, by slug.
func (r *Repo) PlayingTitles(ctx context.Context) ([]app.TitleRef, error) {
	rows, err := gen.New(r.pool).PlayingTitles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]app.TitleRef, len(rows))
	for i, x := range rows {
		out[i] = app.TitleRef{ID: x.ID.String(), Slug: x.Slug}
	}
	return out, nil
}

// HeldStreamDirs implements app.Repository: the dates are the database's.
func (r *Repo) HeldStreamDirs(ctx context.Context, deleteAfter time.Duration) ([]app.HeldDir, error) {
	rows, err := gen.New(r.pool).HeldStreamDirs(ctx, deleteAfter.Microseconds())
	if err != nil {
		return nil, err
	}
	out := make([]app.HeldDir, len(rows))
	for i, x := range rows {
		out[i] = app.HeldDir{AssetID: x.AssetID.String(), Dir: x.Dir, From: x.FreeFrom}
	}
	return out, nil
}
