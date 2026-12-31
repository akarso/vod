// Package postgres stores playback sessions and reads recordings.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/playback/adapters/postgres/gen"
	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

var (
	_ app.Sessions   = (*Sessions)(nil)
	_ app.Recordings = (*Recordings)(nil)
	_ app.Titles     = (*Titles)(nil)
)

// Sessions implements app.Sessions.
type Sessions struct {
	pool     *pgxpool.Pool
	q        *gen.Queries
	lockWait time.Duration
}

// DefaultLockWait bounds how long a start waits for the account's lock,
// holding a pool connection.
const DefaultLockWait = 2 * time.Second

func NewSessions(pool *pgxpool.Pool) *Sessions {
	return &Sessions{pool: pool, q: gen.New(pool), lockWait: DefaultLockWait}
}

// WithLockWait sets the account-lock wait (tests).
func (s *Sessions) WithLockWait(d time.Duration) *Sessions {
	s.lockWait = d
	return s
}

// CreateLimited counts and inserts under the account's advisory lock.
func (s *Sessions) CreateLimited(ctx context.Context, x domain.Session, since time.Time, max int) error {
	ids, err := parseIDs(x.AccountID)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A start waiting for the account's lock holds a pool connection:
		// bounded, and answered as the limit (the account is starting many
		// sessions at once).
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = %d`, s.lockWait.Milliseconds())); err != nil {
			return fmt.Errorf("playback: lock timeout: %w", err)
		}
		q := s.q.WithTx(tx)
		if err := q.LockAccountSessions(ctx, ids[0].String()); err != nil {
			if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "55P03" { // lock_not_available
				return app.ErrBusy
			}
			return fmt.Errorf("playback: lock sessions: %w", err)
		}
		// The short wait is for the account lock only: the insert's key
		// check may wait for a panel edit of the title, as before.
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = 0`); err != nil {
			return fmt.Errorf("playback: lock timeout: %w", err)
		}
		n, err := q.CountSessionsSince(ctx, gen.CountSessionsSinceParams{AccountID: ids[0], CreatedAt: since})
		if err != nil {
			return fmt.Errorf("playback: count sessions: %w", err)
		}
		if n >= int64(max) {
			return app.ErrLimit
		}
		return create(ctx, q, x)
	})
}

// CountSince is 0 for a malformed id: the gate then refuses it, so a start
// and the gate agree.
func (s *Sessions) CountSince(ctx context.Context, accountID string, since time.Time) (int, error) {
	ids, err := parseIDs(accountID)
	if err != nil {
		return 0, nil
	}
	n, err := s.q.CountSessionsSince(ctx, gen.CountSessionsSinceParams{AccountID: ids[0], CreatedAt: since})
	if err != nil {
		return 0, fmt.Errorf("playback: count sessions: %w", err)
	}
	return int(n), nil
}

// Create stores a session without the limit (test fixtures and tools).
func (s *Sessions) Create(ctx context.Context, x domain.Session) error { return create(ctx, s.q, x) }

func create(ctx context.Context, q *gen.Queries, x domain.Session) error {
	ids, err := parseIDs(x.AccountID, x.TitleID, x.AssetID)
	if err != nil {
		return err
	}
	if err := q.CreateSession(ctx, gen.CreateSessionParams{
		ID: x.ID, Kind: string(x.Kind), AccountID: ids[0], TitleID: ids[1], AssetID: ids[2],
		StreamDir: x.StreamDir, CreatedAt: x.CreatedAt,
	}); err != nil {
		return fmt.Errorf("playback: create session: %w", err)
	}
	return nil
}

func (s *Sessions) Get(ctx context.Context, id string) (*domain.Session, error) {
	rows, err := s.q.GetSession(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("playback: get session: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	r := rows[0]
	return &domain.Session{
		ID: r.ID, Kind: domain.Kind(r.Kind), AccountID: r.AccountID.String(), TitleID: r.TitleID.String(),
		AssetID: r.AssetID.String(), StreamDir: r.StreamDir, CreatedAt: r.CreatedAt,
	}, nil
}

// Titles implements app.Titles, reading the catalog's titles table.
type Titles struct{ q *gen.Queries }

func NewTitles(pool *pgxpool.Pool) *Titles { return &Titles{q: gen.New(pool)} }

func (t *Titles) Published(ctx context.Context, titleID string) (bool, error) {
	id, err := uuid.Parse(titleID)
	if err != nil {
		return false, nil
	}
	ok, err := t.q.TitlePublished(ctx, id)
	if err != nil {
		return false, fmt.Errorf("playback: title published: %w", err)
	}
	return ok, nil
}

// Recordings implements app.Recordings, reading the media module's assets table.
type Recordings struct{ q *gen.Queries }

func NewRecordings(pool *pgxpool.Pool) *Recordings { return &Recordings{q: gen.New(pool)} }

func (r *Recordings) Playing(ctx context.Context, titleID string) (string, string, error) {
	id, err := uuid.Parse(titleID)
	if err != nil {
		return "", "", nil
	}
	rows, err := r.q.PlayingRecording(ctx, id)
	if err != nil {
		return "", "", fmt.Errorf("playback: playing recording: %w", err)
	}
	if len(rows) == 0 {
		return "", "", nil
	}
	return rows[0].ID.String(), rows[0].Dir, nil
}

// SessionStream implements app.Recordings.
func (r *Recordings) SessionStream(ctx context.Context, assetID, dir string, grace time.Duration) (app.StreamAccess, error) {
	id, err := uuid.Parse(assetID)
	if err != nil {
		return app.StreamAccess{}, nil
	}
	rows, err := r.q.SessionStream(ctx, gen.SessionStreamParams{ID: id, Dir: dir, GraceUs: grace.Microseconds()})
	if err != nil {
		return app.StreamAccess{}, fmt.Errorf("playback: session stream: %w", err)
	}
	if len(rows) == 0 {
		return app.StreamAccess{}, nil
	}
	return app.StreamAccess{AssetOK: rows[0].AssetOk, DirOK: rows[0].DirOk}, nil
}

func parseIDs(ss ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(ss))
	for i, s := range ss {
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("playback: bad id %q", s)
		}
		out[i] = u
	}
	return out, nil
}

// ReadyAssets lists every ready recording with its current stream
// directory (vod doctor checks their files).
func (r *Recordings) ReadyAssets(ctx context.Context) ([]app.ReadyAsset, error) {
	rows, err := r.q.ReadyAssets(ctx)
	if err != nil {
		return nil, fmt.Errorf("playback: ready assets: %w", err)
	}
	out := make([]app.ReadyAsset, len(rows))
	for i, row := range rows {
		out[i] = app.ReadyAsset{ID: row.ID.String(), Dir: row.Dir}
	}
	return out, nil
}
