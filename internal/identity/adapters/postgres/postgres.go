// Package postgres is the identity module's PostgreSQL adapter.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/identity/adapters/postgres/gen"
	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
)

// Repo implements app.Repository.
type Repo struct {
	pool *pgxpool.Pool // nil on a transaction-bound Repo
	q    *gen.Queries
}

func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool, q: gen.New(pool)} }

// InTx runs fn in one transaction on a Repo bound to it: fn's error rolls everything back.
func (r *Repo) InTx(ctx context.Context, fn func(app.Repository) error) error {
	if r.pool == nil { // already inside a transaction
		return fn(r)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit
	if err := fn(&Repo{q: r.q.WithTx(tx)}); err != nil {
		return busy(err)
	}
	return busy(tx.Commit(ctx))
}

// busy maps a lock timeout (lock_timeout covers every statement of the transaction) and
// a deadlock to app.ErrBusy; other errors pass through.
func busy(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && (pe.Code == "55P03" || pe.Code == "40P01") { // lock_not_available, deadlock_detected
		return app.ErrBusy
	}
	return err
}

func user(id uuid.UUID, email, kind string, role pgtype.Text, disabled bool) domain.User {
	return domain.User{ID: id.String(), Email: email, Kind: domain.Kind(kind), Role: domain.Role(role.String), Disabled: disabled}
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

func (r *Repo) UserByEmail(ctx context.Context, email string) (domain.User, error) {
	x, err := r.q.UserByEmail(ctx, email)
	if err != nil {
		return domain.User{}, notFound(err)
	}
	return user(x.ID, x.Email, x.Kind, x.Role, x.Disabled), nil
}

func (r *Repo) UserByID(ctx context.Context, id string) (domain.User, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return domain.User{}, domain.ErrNotFound
	}
	x, err := r.q.UserByID(ctx, u)
	if err != nil {
		return domain.User{}, notFound(err)
	}
	return user(x.ID, x.Email, x.Kind, x.Role, x.Disabled), nil
}

// EnsureUser returns the account for email, creating a user of the given kind when absent.
func (r *Repo) EnsureUser(ctx context.Context, email string, kind domain.Kind) (domain.User, error) {
	x, err := r.q.InsertShellOrGet(ctx, gen.InsertShellOrGetParams{ID: uuid.New(), Email: email, Kind: string(kind)})
	if err != nil {
		return domain.User{}, err
	}
	return user(x.ID, x.Email, x.Kind, x.Role, x.Disabled), nil
}

// UpsertAdmin creates the user or gives an existing one the role (and re-enables them).
func (r *Repo) UpsertAdmin(ctx context.Context, email string, role domain.Role) (domain.User, bool, error) {
	x, err := r.q.UpsertAdminUser(ctx, gen.UpsertAdminUserParams{ID: uuid.New(), Email: email, Role: pgtype.Text{String: string(role), Valid: true}})
	if err != nil {
		return domain.User{}, false, err
	}
	return user(x.ID, x.Email, x.Kind, x.Role, x.Disabled), x.Created, nil
}

func (r *Repo) InsertLink(ctx context.Context, email string, hash []byte, scope domain.Scope, now, expires time.Time, next string) error {
	return r.q.InsertLoginLink(ctx, gen.InsertLoginLinkParams{ID: uuid.New(), Email: email, TokenHash: hash, Scope: string(scope), ExpiresAt: expires, CreatedAt: now, Next: next})
}

// ConsumeLink marks a matching, unused, unexpired link as used and returns the e-mail it
// was issued to, and where to return after sign-in ("" for none). A link of
// another scope is not touched.
func (r *Repo) ConsumeLink(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (email, next string, err error) {
	row, err := r.q.ConsumeLoginLink(ctx, gen.ConsumeLoginLinkParams{TokenHash: hash, Scope: string(scope), UsedAt: pgtype.Timestamptz{Time: now, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", domain.ErrInvalidLink
	}
	if err != nil {
		return "", "", err
	}
	return row.Email, row.Next, nil
}

// PromoteToRegistered turns a shell account into a registered one (no-op otherwise).
func (r *Repo) PromoteToRegistered(ctx context.Context, userID string) error {
	u, err := uuid.Parse(userID)
	if err != nil {
		return domain.ErrNotFound
	}
	return r.q.PromoteToRegistered(ctx, u)
}

func (r *Repo) TouchLastLogin(ctx context.Context, userID string, now time.Time) error {
	u, err := uuid.Parse(userID)
	if err != nil {
		return domain.ErrNotFound
	}
	return r.q.TouchLastLogin(ctx, gen.TouchLastLoginParams{ID: u, LastLoginAt: pgtype.Timestamptz{Time: now, Valid: true}})
}

func (r *Repo) InsertSession(ctx context.Context, hash []byte, userID string, scope domain.Scope, now, expires time.Time) error {
	u, err := uuid.Parse(userID)
	if err != nil {
		return domain.ErrNotFound
	}
	return r.q.InsertSession(ctx, gen.InsertSessionParams{TokenHash: hash, UserID: u, Scope: string(scope), CreatedAt: now, ExpiresAt: expires})
}

func (r *Repo) SessionUser(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (domain.User, error) {
	x, err := r.q.SessionUser(ctx, gen.SessionUserParams{TokenHash: hash, Scope: string(scope), ExpiresAt: now})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.User{}, domain.ErrNoSession
		}
		return domain.User{}, err
	}
	return user(x.ID, x.Email, x.Kind, x.Role, x.Disabled), nil
}

func (r *Repo) DeleteSession(ctx context.Context, hash []byte) error {
	return r.q.DeleteSession(ctx, hash)
}

// CountRequests returns how many link requests since `since` came from the same e-mail,
// the same IP, and the same e-mail from the same IP.
func (r *Repo) CountRequests(ctx context.Context, email, ip string, since time.Time) (byEmail, byIP, byPair int, err error) {
	c, err := r.q.CountLinkRequests(ctx, gen.CountLinkRequestsParams{Email: email, Ip: ip, CreatedAt: since})
	if err != nil {
		return 0, 0, 0, err
	}
	return int(c.ByEmail), int(c.ByIp), int(c.ByPair), nil
}

func (r *Repo) RecordRequest(ctx context.Context, email, ip string, now time.Time) error {
	return r.q.InsertLinkRequest(ctx, gen.InsertLinkRequestParams{Email: email, Ip: ip, CreatedAt: now})
}

// Advisory-lock classes of the limit check: e-mail and IP keys live in separate spaces.
const (
	lockClassEmail int32 = 1
	lockClassIP    int32 = 2
)

// LockRequests serializes limit checks that share an e-mail or an IP: two advisory locks,
// always taken e-mail first, held to the end of the transaction. Waiting is bounded by
// wait (lock_timeout, which then holds for the rest of the transaction); a timeout or a
// deadlock reports app.ErrBusy, here and from InTx.
func (r *Repo) LockRequests(ctx context.Context, email, ip string, wait time.Duration) error {
	if err := r.q.SetLockTimeout(ctx, fmt.Sprintf("%dms", wait.Milliseconds())); err != nil {
		return err
	}
	for _, k := range []gen.LockLinkRequestKeyParams{{Class: lockClassEmail, Key: email}, {Class: lockClassIP, Key: ip}} {
		if err := r.q.LockLinkRequestKey(ctx, k); err != nil {
			return busy(err)
		}
	}
	return nil
}

// HoldEmailLock takes, in tx, the lock the limit check takes for email, until tx ends.
// For tests that need a request to queue behind a slow transaction.
func HoldEmailLock(ctx context.Context, tx pgx.Tx, email string) error {
	return gen.New(tx).LockLinkRequestKey(ctx, gen.LockLinkRequestKeyParams{Class: lockClassEmail, Key: email})
}

// MarkLinkSendFailed records that the mail with an unused link may not have arrived, so the
// link no longer holds the admin cooldown. The link itself keeps working.
func (r *Repo) MarkLinkSendFailed(ctx context.Context, hash []byte, now time.Time) error {
	return r.q.MarkLinkSendFailed(ctx, gen.MarkLinkSendFailedParams{TokenHash: hash, SendFailedAt: pgtype.Timestamptz{Time: now, Valid: true}})
}

// RecentLink reports whether an unused link for email and scope was issued after since and
// its mail went out (as far as the sender knows).
func (r *Repo) RecentLink(ctx context.Context, email string, scope domain.Scope, since time.Time) (bool, error) {
	return r.q.RecentLoginLink(ctx, gen.RecentLoginLinkParams{Email: email, Scope: string(scope), CreatedAt: since})
}

// Purge deletes up to limit expired links, expired sessions and old request records each,
// and returns how many it removed. Call it until it returns less than limit per table.
func (r *Repo) Purge(ctx context.Context, linksBefore, sessionsBefore, requestsBefore time.Time, limit int) (links, sessions, requests int64, err error) {
	l := int32(limit)
	if links, err = r.q.PurgeLoginLinks(ctx, gen.PurgeLoginLinksParams{ExpiresAt: linksBefore, Limit: l}); err != nil {
		return
	}
	if sessions, err = r.q.PurgeSessions(ctx, gen.PurgeSessionsParams{ExpiresAt: sessionsBefore, Limit: l}); err != nil {
		return
	}
	requests, err = r.q.PurgeLinkRequests(ctx, gen.PurgeLinkRequestsParams{CreatedAt: requestsBefore, Limit: l})
	return
}
