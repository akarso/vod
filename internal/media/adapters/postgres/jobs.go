package postgres

import (
	"context"
	"encoding/json"
	"errors"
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

// Encoding events. Payload: {"job_id","asset_id","title_id"}, plus "code"
// on EncodingFailed (also "cancelled").
const (
	EventEncodingStarted   = "EncodingStarted"
	EventEncodingFailed    = "EncodingFailed"
	EventEncodingCompleted = "EncodingCompleted"
	// EventAssetReady: a recording is packaged and is the one viewers
	// watch. Payload: {"asset_id","title_id","replaced_asset_id"}, the last
	// null when the title had no ready recording before.
	EventAssetReady = "AssetReady"
)

// Jobs implements app.JobStore.
type Jobs struct {
	pool *pgxpool.Pool
	pub  Publisher
	now  func() time.Time
}

func NewJobs(pool *pgxpool.Pool, pub Publisher, now func() time.Time) *Jobs {
	return &Jobs{pool: pool, pub: pub, now: now}
}

var _ app.JobStore = (*Jobs)(nil)

func publishJob(ctx context.Context, tx pgx.Tx, pub Publisher, at time.Time, typ string, jobID, assetID, titleID uuid.UUID, code string) error {
	p := map[string]any{"job_id": jobID.String(), "asset_id": assetID.String(), "title_id": titleID.String()}
	if code != "" {
		p["code"] = code
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := pub.Publish(ctx, tx, eventbus.Event{Type: typ, Payload: payload, OccurredAt: at}); err != nil {
		return fmt.Errorf("publish %s: %w", typ, err)
	}
	return nil
}

// publishForAsset publishes a job event, reading the asset's title.
func publishForAsset(ctx context.Context, tx pgx.Tx, pub Publisher, at time.Time, typ string, jobID, assetID uuid.UUID, code string) error {
	rows, err := gen.New(tx).GetAsset(ctx, assetID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("asset %s not found", assetID)
	}
	return publishJob(ctx, tx, pub, at, typ, jobID, assetID, rows[0].TitleID, code)
}

func tokenOf(s string) (pgtype.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}, app.ErrLeaseLost
	}
	return pgtype.UUID{Bytes: u, Valid: true}, nil
}

func ids(jobID, token string) (uuid.UUID, pgtype.UUID, error) {
	id, err := uuid.Parse(jobID)
	if err != nil {
		return uuid.Nil, pgtype.UUID{}, app.ErrLeaseLost
	}
	tok, err := tokenOf(token)
	return id, tok, err
}

func (j *Jobs) RequeueExpired(ctx context.Context) (int, int, error) {
	var requeued, failed int
	err := db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		requeued, failed = 0, 0
		rows, err := gen.New(tx).RequeueExpired(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.State == string(domain.JobQueued) {
				requeued++
				continue
			}
			if r.State == string(domain.JobFailed) {
				failed++
			}
			if err := publishForAsset(ctx, tx, j.pub, j.now(), EventEncodingFailed, r.ID, r.AssetID, r.ErrorCode.String); err != nil {
				return err
			}
		}
		return nil
	})
	return requeued, failed, err
}

func (j *Jobs) Claim(ctx context.Context, owner string, lease time.Duration) (*app.Claimed, error) {
	var out *app.Claimed
	err := db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		out = nil
		q := gen.New(tx)
		token := uuid.New()
		rows, err := q.ClaimJob(ctx, gen.ClaimJobParams{
			Owner: pgtype.Text{String: owner, Valid: true}, Token: pgtype.UUID{Bytes: token, Valid: true}, LeaseSecs: lease.Seconds(),
		})
		if err != nil || len(rows) == 0 {
			return err
		}
		job := rows[0]
		assets, err := q.GetAsset(ctx, job.AssetID)
		if err != nil {
			return err
		}
		if len(assets) == 0 {
			return fmt.Errorf("asset %s of job %s not found", job.AssetID, job.ID)
		}
		a := toDomain(assets[0])
		var rends []domain.Rendition
		if a.State == domain.StateEncoded || a.State == domain.StateReady { // encoded before: this job only packages
			rs, err := q.Renditions(ctx, job.AssetID)
			if err != nil {
				return err
			}
			rends = renditionsOf(rs)
		}
		if err := publishJob(ctx, tx, j.pub, j.now(), EventEncodingStarted, job.ID, job.AssetID, assets[0].TitleID, ""); err != nil {
			return err
		}
		out = &app.Claimed{Job: jobToDomain(job), Asset: a, Token: token.String(), Renditions: rends}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (j *Jobs) Renew(ctx context.Context, jobID, token string, progress float64, eta int, lease time.Duration) (bool, error) {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return false, err
	}
	e := pgtype.Int4{}
	if eta > 0 {
		e = pgtype.Int4{Int32: int32(eta), Valid: true}
	}
	rows, err := gen.New(j.pool).RenewJob(ctx, gen.RenewJobParams{
		ID: id, LeaseToken: tok, Progress: float32(progress), EtaSeconds: e, LeaseSecs: lease.Seconds(),
	})
	if err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return false, app.ErrLeaseLost
	}
	return rows[0], nil
}

func (j *Jobs) MarkEncoded(ctx context.Context, jobID, token string, r app.EncodeResult) (bool, error) {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return false, err
	}
	var superseded bool
	err = db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		superseded = false
		q := gen.New(tx)
		held, err := q.JobAsset(ctx, gen.JobAssetParams{ID: id, LeaseToken: tok})
		if err != nil {
			return err
		}
		if len(held) == 0 {
			return app.ErrLeaseLost
		}
		// Lock the asset before the job, in the same order as Repo.Insert.
		assets, err := q.LockAsset(ctx, held[0])
		if err != nil {
			return err
		}
		if len(assets) == 0 {
			return fmt.Errorf("asset %s not found", held[0])
		}
		a := assets[0]
		if a.State == string(domain.StateSuperseded) {
			superseded = true
			return j.finish(ctx, tx, id, tok, domain.JobCancelled, domain.CodeCancelled, "")
		}
		job, err := q.HoldJob(ctx, gen.HoldJobParams{ID: id, LeaseToken: tok})
		if err != nil {
			return err
		}
		if len(job) == 0 {
			return app.ErrLeaseLost
		}
		p := r.Probe
		if err := q.MarkAssetEncoded(ctx, gen.MarkAssetEncodedParams{
			ID:         a.ID,
			DurationMs: pgtype.Int8{Int64: p.DurationMS, Valid: true},
			Width:      pgtype.Int4{Int32: int32(p.Width), Valid: true},
			Height:     pgtype.Int4{Int32: int32(p.Height), Valid: true},
			HasAudio:   pgtype.Bool{Bool: p.HasAudio, Valid: true},
		}); err != nil {
			return err
		}
		for _, rd := range r.Renditions {
			if err := q.InsertRendition(ctx, gen.InsertRenditionParams{
				AssetID: a.ID, Name: rd.Name, Width: int32(rd.Width), Height: int32(rd.Height), BitrateKbps: int32(rd.BitrateK),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return superseded, nil
}

// errDirGone: the reserved directory's row is gone (the sweep removed a
// stale reservation); Ready rolls back and gives the job back.
var errDirGone = errors.New("media: reserved stream directory gone")

// ReserveStreamDir numbers the held job's next stream directory and records
// it as pending, in a transaction of its own: a crash after it leaves only
// an unused number and a pending row the sweep removes with its directory.
func (j *Jobs) ReserveStreamDir(ctx context.Context, jobID, token string) (dir, current string, err error) {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return "", "", err
	}
	err = db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		held, err := q.JobAsset(ctx, gen.JobAssetParams{ID: id, LeaseToken: tok})
		if err != nil {
			return err
		}
		if len(held) == 0 {
			return app.ErrLeaseLost
		}
		asset := held[0]
		if _, err := q.LockAsset(ctx, asset); err != nil {
			return err
		}
		n, err := q.NextStreamSeq(ctx, asset)
		if err != nil {
			return err
		}
		dir = domain.StreamDirName(int(n))
		if err := q.InsertPendingStreamDir(ctx, gen.InsertPendingStreamDirParams{AssetID: asset, Dir: dir}); err != nil {
			return err
		}
		cur, err := q.CurrentStreamDir(ctx, asset)
		if err != nil {
			return err
		}
		current = ""
		if len(cur) > 0 {
			current = cur[0]
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return dir, current, nil
}

// switchStreamDir makes dir, a reserved stream-<n>, the asset's current
// directory and retires the previous one.
func switchStreamDir(ctx context.Context, q *gen.Queries, asset uuid.UUID, dir string) error {
	if !domain.ValidStreamDir(dir) || dir == domain.LegacyStreamDir {
		return fmt.Errorf("media: bad stream directory %q", dir)
	}
	if err := q.RetireCurrentStreamDir(ctx, gen.RetireCurrentStreamDirParams{AssetID: asset, Dir: dir}); err != nil {
		return err
	}
	n, err := q.PromoteStreamDir(ctx, gen.PromoteStreamDirParams{AssetID: asset, Dir: dir})
	if err != nil {
		return err
	}
	if n != 1 {
		return errDirGone
	}
	return nil
}

func (j *Jobs) Ready(ctx context.Context, jobID, token string, subtitlesRev int, dir string) (app.ReadyResult, error) {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return app.ReadyResult{}, err
	}
	var out app.ReadyResult
	err = db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		out = app.ReadyResult{}
		q := gen.New(tx)
		held, err := q.JobAsset(ctx, gen.JobAssetParams{ID: id, LeaseToken: tok})
		if err != nil {
			return err
		}
		if len(held) == 0 {
			return app.ErrLeaseLost
		}
		rows, err := q.GetAsset(ctx, held[0])
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return fmt.Errorf("asset %s not found", held[0])
		}
		title := rows[0].TitleID
		// The title, then its assets, then the job: the order Repo.Insert takes.
		if err := q.LockTitle(ctx, title); err != nil {
			return err
		}
		locked, err := q.LockAsset(ctx, held[0]) // its state now, after the locks
		if err != nil {
			return err
		}
		a := locked[0]
		switch domain.AssetState(a.State) {
		case domain.StateSuperseded:
			out.Superseded = true
			return j.finish(ctx, tx, id, tok, domain.JobCancelled, domain.CodeCancelled, "")
		case domain.StateEncoded, domain.StateReady:
		default:
			return fmt.Errorf("asset %s is %s, want encoded or ready", a.ID, a.State)
		}
		if err := switchStreamDir(ctx, q, a.ID, dir); err != nil {
			return err
		}
		done, err := q.FinishJob(ctx, gen.FinishJobParams{State: string(domain.JobSucceeded), ID: id, Token: tok})
		if err != nil {
			return err
		}
		if len(done) == 0 {
			return app.ErrLeaseLost
		}
		if int(a.SubtitlesRev) != subtitlesRev { // changed while packaging: package them too
			if _, err := q.InsertJob(ctx, gen.InsertJobParams{ID: uuid.New(), AssetID: a.ID, Kind: jobKindRepack}); err != nil {
				return err
			}
		}
		if domain.AssetState(a.State) == domain.StateReady { // a repack: the stream was swapped, nothing else changes
			return publishJob(ctx, tx, j.pub, j.now(), EventEncodingCompleted, id, a.ID, title, "")
		}
		prev, err := q.PlayingAsset(ctx, title)
		if err != nil {
			return err
		}
		// Before the new ready: one ready per title holds at every row.
		old, err := q.SupersedeOthersForReady(ctx, gen.SupersedeOthersForReadyParams{TitleID: title, ID: a.ID})
		if err != nil {
			return err
		}
		if err := cancelJobsOf(ctx, tx, j.pub, j.now(), title, old); err != nil { // a repack of the replaced one
			return err
		}
		if err := q.MarkAssetReady(ctx, a.ID); err != nil {
			return err
		}
		var replaced any
		if len(prev) > 0 {
			replaced = prev[0].ID.String()
		}
		payload, err := json.Marshal(map[string]any{
			"asset_id": a.ID.String(), "title_id": title.String(), "replaced_asset_id": replaced,
		})
		if err != nil {
			return err
		}
		if err := j.pub.Publish(ctx, tx, eventbus.Event{Type: EventAssetReady, Payload: payload, OccurredAt: j.now()}); err != nil {
			return fmt.Errorf("publish %s: %w", EventAssetReady, err)
		}
		if err := publishJob(ctx, tx, j.pub, j.now(), EventEncodingCompleted, id, a.ID, title, ""); err != nil {
			return err
		}
		for _, o := range old {
			out.Replaced = append(out.Replaced, toDomain(o))
		}
		if len(prev) > 0 {
			out.PrevReady = prev[0].ID.String()
		}
		return nil
	})
	if errors.Is(err, errDirGone) {
		if err := j.Release(ctx, jobID, token); err != nil {
			return app.ReadyResult{}, err
		}
		return app.ReadyResult{DirGone: true}, nil
	}
	if err != nil {
		return app.ReadyResult{}, err
	}
	return out, nil
}

// finish ends a held job as failed or cancelled and publishes EncodingFailed.
func (j *Jobs) finish(ctx context.Context, tx pgx.Tx, id uuid.UUID, tok pgtype.UUID, state domain.JobState, code, detail string) error {
	p := gen.FinishJobParams{State: string(state), ID: id, Token: tok, ErrorCode: pgtype.Text{String: code, Valid: code != ""}}
	if detail != "" {
		p.ErrorDetail = pgtype.Text{String: detail, Valid: true}
	}
	rows, err := gen.New(tx).FinishJob(ctx, p)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return app.ErrLeaseLost
	}
	return publishForAsset(ctx, tx, j.pub, j.now(), EventEncodingFailed, id, rows[0], code)
}

func (j *Jobs) Fail(ctx context.Context, jobID, token, code, detail string) error {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return err
	}
	return db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		return j.finish(ctx, tx, id, tok, domain.JobFailed, code, detail)
	})
}

func (j *Jobs) Cancel(ctx context.Context, jobID, token string) error {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return err
	}
	return db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		return j.finish(ctx, tx, id, tok, domain.JobCancelled, domain.CodeCancelled, "")
	})
}

func (j *Jobs) Release(ctx context.Context, jobID, token string) error {
	id, tok, err := ids(jobID, token)
	if err != nil {
		return err
	}
	return db.WithTx(ctx, j.pool, func(tx pgx.Tx) error {
		rows, err := gen.New(tx).ReleaseJob(ctx, gen.ReleaseJobParams{ID: id, LeaseToken: tok})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return app.ErrLeaseLost
		}
		if rows[0].State == string(domain.JobCancelled) { // cancel was requested meanwhile
			return publishForAsset(ctx, tx, j.pub, j.now(), EventEncodingFailed, id, rows[0].AssetID, domain.CodeCancelled)
		}
		return nil
	})
}

func (j *Jobs) LiveTokens(ctx context.Context) (map[string]bool, error) {
	rows, err := gen.New(j.pool).LiveTokens(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, t := range rows {
		out[t.String()] = true
	}
	return out, nil
}

func (j *Jobs) Beat(ctx context.Context, owner string) error {
	return gen.New(j.pool).Beat(ctx, owner)
}

func jobToDomain(r gen.EncodingJob) domain.Job {
	j := domain.Job{
		ID: r.ID.String(), AssetID: r.AssetID.String(), State: domain.JobState(r.State),
		Progress: float64(r.Progress), ErrorCode: r.ErrorCode.String, ErrorDetail: r.ErrorDetail.String,
		CancelRequested: r.CancelRequested, Interruptions: int(r.Interruptions), CreatedAt: r.CreatedAt,
	}
	if r.EtaSeconds.Valid {
		j.ETASeconds = int(r.EtaSeconds.Int32)
	}
	if r.StartedAt.Valid {
		j.StartedAt = r.StartedAt.Time
	}
	if r.FinishedAt.Valid {
		j.FinishedAt = r.FinishedAt.Time
	}
	if r.LeaseUntil.Valid {
		j.LeaseUntil = r.LeaseUntil.Time
	}
	return j
}

// LatestJob is the asset's newest job, or nil.
func (r *Repo) LatestJob(ctx context.Context, assetID string) (*domain.Job, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return nil, nil
	}
	rows, err := gen.New(r.pool).LatestJob(ctx, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	j := jobToDomain(rows[0])
	return &j, nil
}

// RequestCancel cancels the asset's queued job, or asks the encoder to
// stop its running one. Without an active job it does nothing.
func (r *Repo) RequestCancel(ctx context.Context, assetID string) error {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return nil
	}
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		rows, err := q.LockLatestJob(ctx, id)
		if err != nil || len(rows) == 0 {
			return err
		}
		job := rows[0]
		switch domain.JobState(job.State) {
		case domain.JobQueued:
			done, err := q.CancelQueuedJob(ctx, job.ID)
			if err != nil || len(done) == 0 {
				return err
			}
			return publishForAsset(ctx, tx, r.pub, r.now(), EventEncodingFailed, job.ID, id, domain.CodeCancelled)
		case domain.JobRunning:
			return q.RequestCancelJob(ctx, job.ID)
		}
		return nil
	})
}

// Retry queues a new job after a failed or cancelled one, for an asset
// that is uploaded (encode), encoded (package) or ready (repack). An
// encoded asset whose job succeeded was never packaged (an old encoder
// finished it): it may be retried too.
func (r *Repo) Retry(ctx context.Context, assetID, by string) error {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return domain.ErrJobState
	}
	var author pgtype.UUID
	if u, err := uuid.Parse(by); err == nil {
		author = pgtype.UUID{Bytes: u, Valid: true}
	}
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		assets, err := q.LockAsset(ctx, id)
		if err != nil {
			return err
		}
		if len(assets) == 0 {
			return domain.ErrJobState
		}
		state := domain.AssetState(assets[0].State)
		kind := jobKindEncode
		switch state {
		case domain.StateUploaded, domain.StateEncoded:
		case domain.StateReady: // a failed repack: package again
			kind = jobKindRepack
		default:
			return domain.ErrJobState
		}
		latest, err := q.LockLatestJob(ctx, id)
		if err != nil {
			return err
		}
		if len(latest) > 0 {
			switch js := domain.JobState(latest[0].State); {
			case js == domain.JobFailed, js == domain.JobCancelled:
			// encoded by a PR 3 encoder that finished after migration 7: never packaged
			case js == domain.JobSucceeded && state == domain.StateEncoded:
			default:
				return domain.ErrJobState
			}
		} else if state == domain.StateReady {
			return domain.ErrJobState
		}
		n, err := q.InsertJob(ctx, gen.InsertJobParams{ID: uuid.New(), AssetID: id, CreatedBy: author, Kind: kind})
		if err != nil {
			return err
		}
		if n == 0 {
			return domain.ErrJobState
		}
		return nil
	})
}

// EncoderSeen is the newest encoder heartbeat; zero when none was ever seen.
func (r *Repo) EncoderSeen(ctx context.Context) (time.Time, error) {
	t, err := gen.New(r.pool).EncoderSeen(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if t.Unix() <= 0 {
		return time.Time{}, nil
	}
	return t, nil
}

// Renditions are the asset's encoded rungs, largest first.
func (r *Repo) Renditions(ctx context.Context, assetID string) ([]domain.Rendition, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return nil, nil
	}
	rows, err := gen.New(r.pool).Renditions(ctx, id)
	if err != nil {
		return nil, err
	}
	return renditionsOf(rows), nil
}

func renditionsOf(rows []gen.RenditionsRow) []domain.Rendition {
	out := make([]domain.Rendition, len(rows))
	for i, x := range rows {
		out[i] = domain.Rendition{Name: x.Name, Width: int(x.Width), Height: int(x.Height), BitrateK: int(x.BitrateKbps)}
	}
	return out
}

// enqueue queues the new asset's first job and cancels the active jobs of
// the assets it supersedes, inside Insert's transaction.
func (r *Repo) enqueue(ctx context.Context, tx pgx.Tx, a uuid.UUID, title uuid.UUID, by pgtype.UUID, old []gen.Asset) error {
	q := gen.New(tx)
	if _, err := q.InsertJob(ctx, gen.InsertJobParams{ID: uuid.New(), AssetID: a, CreatedBy: by, Kind: jobKindEncode}); err != nil {
		return fmt.Errorf("queue encoding: %w", err)
	}
	return cancelJobsOf(ctx, tx, r.pub, r.now(), title, old)
}

// cancelJobsOf cancels the queued jobs of superseded assets (with
// EncodingFailed) and asks the encoder to stop their running ones.
func cancelJobsOf(ctx context.Context, tx pgx.Tx, pub Publisher, at time.Time, title uuid.UUID, old []gen.Asset) error {
	if len(old) == 0 {
		return nil
	}
	q := gen.New(tx)
	oldIDs := make([]uuid.UUID, len(old))
	for i, o := range old {
		oldIDs[i] = o.ID
	}
	cancelled, err := q.CancelQueuedJobs(ctx, oldIDs)
	if err != nil {
		return err
	}
	for _, c := range cancelled {
		if err := publishJob(ctx, tx, pub, at, EventEncodingFailed, c.ID, c.AssetID, title, domain.CodeCancelled); err != nil {
			return err
		}
	}
	_, err = q.RequestCancelRunning(ctx, oldIDs)
	return err
}

// SweepInfo implements app.Repository: which rows may go is decided by the
// database's clock.
func (r *Repo) SweepInfo(ctx context.Context, ids []string, deleteAfter, orphanAge time.Duration) (map[string]app.AssetSweep, error) {
	us := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if u, err := uuid.Parse(id); err == nil {
			us = append(us, u)
		}
	}
	q := gen.New(r.pool)
	assets, err := q.SweepAssets(ctx, gen.SweepAssetsParams{DeleteAfterUs: deleteAfter.Microseconds(), Ids: us})
	if err != nil {
		return nil, err
	}
	dirs, err := q.SweepDirs(ctx, gen.SweepDirsParams{DeleteAfterUs: deleteAfter.Microseconds(), OrphanUs: orphanAge.Microseconds(), Ids: us})
	if err != nil {
		return nil, err
	}
	out := make(map[string]app.AssetSweep, len(assets))
	for _, a := range assets {
		out[a.ID.String()] = app.AssetSweep{State: domain.AssetState(a.State), Expired: a.Expired, Dirs: map[string]app.DirSweep{}}
	}
	for _, d := range dirs {
		if a, ok := out[d.AssetID.String()]; ok {
			a.Dirs[d.Dir] = app.DirSweep{State: d.State, Expired: d.Expired}
		}
	}
	return out, nil
}

// DeleteExpiredStreamDirRow implements app.Repository: the expiry is
// checked again by the database's clock in the same statement.
func (r *Repo) DeleteExpiredStreamDirRow(ctx context.Context, assetID, dir string, deleteAfter, orphanAge time.Duration) (bool, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return false, err
	}
	n, err := gen.New(r.pool).DeleteExpiredStreamDirRow(ctx, gen.DeleteExpiredStreamDirRowParams{
		AssetID: id, Dir: dir, DeleteAfterUs: deleteAfter.Microseconds(), OrphanUs: orphanAge.Microseconds()})
	return n == 1, err
}

// DeleteStreamDirRows implements app.Repository.
func (r *Repo) DeleteStreamDirRows(ctx context.Context, assetID string) error {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return err
	}
	return gen.New(r.pool).DeleteStreamDirRows(ctx, id)
}
