package postgres

import (
	"context"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/akarso/vod/internal/media/adapters/postgres/gen"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/db"
)

// Job kinds: an encode runs the whole pipeline (packaging included); a
// repack only packages a ready recording again, and goes first.
const (
	jobKindEncode = "encode"
	jobKindRepack = "repack"
)

func optUUID(s string) pgtype.UUID {
	if u, err := uuid.Parse(s); err == nil {
		return pgtype.UUID{Bytes: u, Valid: true}
	}
	return pgtype.UUID{}
}

// changeSubtitles runs change on a locked asset that is not superseded.
// When change reports a change, the asset's subtitles_rev goes up and a
// ready asset is queued for repacking (an active job is left alone: it
// reads the subtitles when it packages).
func (r *Repo) changeSubtitles(ctx context.Context, assetID, by string, change func(q *gen.Queries, id uuid.UUID) (bool, error)) error {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return domain.ErrJobState
	}
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		rows, err := q.LockAsset(ctx, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 || domain.AssetState(rows[0].State) == domain.StateSuperseded {
			return domain.ErrJobState
		}
		changed, err := change(q, id)
		if err != nil || !changed {
			return err
		}
		if err := q.BumpSubtitlesRev(ctx, id); err != nil {
			return err
		}
		if domain.AssetState(rows[0].State) != domain.StateReady {
			return nil
		}
		_, err = q.InsertJob(ctx, gen.InsertJobParams{ID: uuid.New(), AssetID: id, CreatedBy: optUUID(by), Kind: jobKindRepack})
		return err
	})
}

// SetSubtitle stores (or replaces) the asset's subtitles in lang.
func (r *Repo) SetSubtitle(ctx context.Context, assetID, lang string, p domain.ParsedSubtitles, by string) error {
	return r.changeSubtitles(ctx, assetID, by, func(q *gen.Queries, id uuid.UUID) (bool, error) {
		err := q.UpsertSubtitle(ctx, gen.UpsertSubtitleParams{
			AssetID: id, Lang: lang, Body: p.Body, Cues: int32(p.Cues), LastEndMs: p.LastEndMS, UploadedBy: optUUID(by),
		})
		return err == nil, err
	})
}

// DeleteSubtitle removes the asset's subtitles in lang; none is no change.
func (r *Repo) DeleteSubtitle(ctx context.Context, assetID, lang string) error {
	return r.changeSubtitles(ctx, assetID, "", func(q *gen.Queries, id uuid.UUID) (bool, error) {
		n, err := q.DeleteSubtitle(ctx, gen.DeleteSubtitleParams{AssetID: id, Lang: lang})
		return n > 0, err
	})
}

// CopySubtitles copies every language from the newest older asset of the
// title that has subtitles, and reports how many; 0 when there is none.
func (r *Repo) CopySubtitles(ctx context.Context, toAssetID, by string) (int, error) {
	var copied int64
	err := r.changeSubtitles(ctx, toAssetID, by, func(q *gen.Queries, id uuid.UUID) (bool, error) {
		from, err := q.OlderWithSubtitles(ctx, id)
		if err != nil || len(from) == 0 {
			return false, err
		}
		copied, err = q.CopySubtitlesFrom(ctx, gen.CopySubtitlesFromParams{ToID: id, By: optUUID(by), FromID: from[0]})
		return copied > 0, err
	})
	return int(copied), err
}

// Subtitles lists the asset's subtitles by language.
func (r *Repo) Subtitles(ctx context.Context, assetID string) ([]domain.SubtitleInfo, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return nil, nil
	}
	rows, err := gen.New(r.pool).ListSubtitleInfo(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SubtitleInfo, len(rows))
	for i, x := range rows {
		out[i] = domain.SubtitleInfo{Lang: x.Lang, Cues: int(x.Cues), UpdatedAt: x.UpdatedAt}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Lang < out[j].Lang })
	return out, nil
}

// HasOlderSubtitles reports whether an older asset of the title has
// subtitles to copy.
func (r *Repo) HasOlderSubtitles(ctx context.Context, assetID string) (bool, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return false, nil
	}
	rows, err := gen.New(r.pool).OlderWithSubtitles(ctx, id)
	return len(rows) > 0, err
}

// Subtitles are the held job's asset's subtitles and their revision. The
// asset row is share-locked while both are read, so they belong together.
func (j *Jobs) Subtitles(ctx context.Context, jobID, token string) ([]domain.Subtitle, int, error) {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return nil, 0, err
	}
	var subs []domain.Subtitle
	var rev int
	err = db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		subs, rev = nil, 0
		q := gen.New(tx)
		held, err := q.JobAsset(ctx, gen.JobAssetParams{ID: id, LeaseToken: tok})
		if err != nil {
			return err
		}
		if len(held) == 0 {
			return app.ErrLeaseLost
		}
		revs, err := q.SubtitlesRevShared(ctx, held[0])
		if err != nil {
			return err
		}
		if len(revs) == 0 {
			return fmt.Errorf("asset %s not found", held[0])
		}
		rev = int(revs[0])
		rows, err := q.SubtitleBodies(ctx, held[0])
		if err != nil {
			return err
		}
		for _, x := range rows {
			subs = append(subs, domain.Subtitle{Lang: x.Lang, Body: x.Body, LastEndMS: x.LastEndMs})
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return subs, rev, nil
}
