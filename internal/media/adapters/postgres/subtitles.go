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
// reads the subtitles when it packages). It reports whether the change is
// live: made to the ready asset, so a repack queued or running carries it
// to viewers.
//
// When the asset is the watched (ready) recording, spread (if not nil)
// then makes the same change to each newer recording holding subtitles
// copied from it (a reencode, the copy button), so a change made while it
// is processed reaches viewers once it takes over. spread reports whether
// it changed the copy.
func (r *Repo) changeSubtitles(ctx context.Context, assetID, by string, change func(q *gen.Queries, id uuid.UUID) (bool, error), spread func(q *gen.Queries, from uuid.UUID, to gen.CopiesOfRow) (bool, error)) (bool, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return false, domain.ErrJobState
	}
	live := false
	err = db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		live = false // a retried transaction starts over
		q := gen.New(tx)
		seen, err := q.GetAsset(ctx, id)
		if err != nil {
			return err
		}
		if len(seen) == 0 {
			return domain.ErrJobState
		}
		// The title, then its assets: the order Repo.Insert and Jobs.Ready take.
		if err := q.LockTitle(ctx, seen[0].TitleID); err != nil {
			return err
		}
		rows, err := q.LockAsset(ctx, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 || domain.AssetState(rows[0].State) == domain.StateSuperseded {
			return domain.ErrJobState
		}
		ready := domain.AssetState(rows[0].State) == domain.StateReady
		changed, err := change(q, id)
		if err != nil || !changed {
			return err
		}
		if err := bumpSubtitles(ctx, q, id, ready, by); err != nil {
			return err
		}
		live = ready
		if !ready || spread == nil {
			return nil
		}
		copies, err := q.CopiesOf(ctx, id)
		if err != nil {
			return err
		}
		for _, c := range copies {
			changed, err := spread(q, id, c)
			if err != nil {
				return err
			}
			// Newer than the one ready recording, so not ready itself: its
			// packaging reads the subtitles, or Ready sees the new rev.
			if changed {
				if err := bumpSubtitles(ctx, q, c.ID, false, by); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return live && err == nil, err
}

// copiedFrom reports whether asset to's subtitles in lang are absent
// (none) or a copy of from's (isCopy); otherwise they are its own.
func copiedFrom(ctx context.Context, q *gen.Queries, from, to uuid.UUID, lang string) (none, isCopy bool, err error) {
	src, err := q.SubtitleSource(ctx, gen.SubtitleSourceParams{AssetID: to, Lang: lang})
	if err != nil || len(src) == 0 {
		return err == nil, false, err
	}
	return false, src[0].Valid && uuid.UUID(src[0].Bytes) == from, nil
}

// bumpSubtitles raises the asset's subtitles_rev and, for a ready asset,
// queues a repack.
func bumpSubtitles(ctx context.Context, q *gen.Queries, id uuid.UUID, ready bool, by string) error {
	if err := q.BumpSubtitlesRev(ctx, id); err != nil {
		return err
	}
	if !ready {
		return nil
	}
	_, err := q.InsertJob(ctx, gen.InsertJobParams{ID: uuid.New(), AssetID: id, CreatedBy: optUUID(by), Kind: jobKindRepack})
	return err
}

// SetSubtitle stores (or replaces) the asset's subtitles in lang, as
// uploaded for it, and reports whether the change is live. On the watched
// recording they also go to its copies that have none in lang or a copy,
// if they fit the copy's length; a copy they do not fit is marked as behind.
func (r *Repo) SetSubtitle(ctx context.Context, assetID, lang string, p domain.ParsedSubtitles, by string) (bool, error) {
	upsert := func(q *gen.Queries, id uuid.UUID, from pgtype.UUID) error {
		return q.UpsertSubtitle(ctx, gen.UpsertSubtitleParams{
			AssetID: id, Lang: lang, Body: p.Body, Cues: int32(p.Cues), LastEndMs: p.LastEndMS, UploadedBy: optUUID(by), CopiedFrom: from,
		})
	}
	return r.changeSubtitles(ctx, assetID, by, func(q *gen.Queries, id uuid.UUID) (bool, error) {
		return true, upsert(q, id, pgtype.UUID{})
	}, func(q *gen.Queries, from uuid.UUID, to gen.CopiesOfRow) (bool, error) {
		none, isCopy, err := copiedFrom(ctx, q, from, to.ID, lang)
		if err != nil || (!none && !isCopy) {
			return false, err
		}
		if p.Fits(to.DurationMs.Int64) != nil {
			// Too long for it: the copy stays as it was, marked as behind.
			if isCopy {
				err = q.MarkCopyBehind(ctx, gen.MarkCopyBehindParams{AssetID: to.ID, Lang: lang})
			}
			return false, err
		}
		return true, upsert(q, to.ID, pgtype.UUID{Bytes: from, Valid: true})
	})
}

// DeleteSubtitle removes the asset's subtitles in lang; none is no change
// (and not live). On the watched recording it also removes its copies' copy.
func (r *Repo) DeleteSubtitle(ctx context.Context, assetID, lang string) (bool, error) {
	del := func(q *gen.Queries, id uuid.UUID) (bool, error) {
		n, err := q.DeleteSubtitle(ctx, gen.DeleteSubtitleParams{AssetID: id, Lang: lang})
		return n > 0, err
	}
	return r.changeSubtitles(ctx, assetID, "", del, func(q *gen.Queries, from uuid.UUID, to gen.CopiesOfRow) (bool, error) {
		_, isCopy, err := copiedFrom(ctx, q, from, to.ID, lang)
		if err != nil || !isCopy {
			return false, err
		}
		return del(q, to.ID)
	})
}

// CopySubtitles copies every language from the newest older asset of the
// title that has subtitles, and reports how many (0 when there is none) and
// whether the change is live.
func (r *Repo) CopySubtitles(ctx context.Context, toAssetID, by string) (int, bool, error) {
	var copied int64
	live, err := r.changeSubtitles(ctx, toAssetID, by, func(q *gen.Queries, id uuid.UUID) (bool, error) {
		from, err := q.OlderWithSubtitles(ctx, id)
		if err != nil || len(from) == 0 {
			return false, err
		}
		copied, err = q.CopySubtitlesFrom(ctx, gen.CopySubtitlesFromParams{ToID: id, By: optUUID(by), FromID: from[0]})
		return copied > 0, err
	}, nil)
	return int(copied), live, err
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
		out[i] = domain.SubtitleInfo{Lang: x.Lang, Cues: int(x.Cues), UpdatedAt: x.UpdatedAt, Behind: x.CopyBehind}
		if x.CopiedFrom.Valid {
			out[i].CopiedFrom = uuid.UUID(x.CopiedFrom.Bytes).String()
		}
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
