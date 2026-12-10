// Package postgres is the identity module's PostgreSQL adapter.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/identity/adapters/postgres/gen"
	"github.com/akarso/vod/internal/identity/domain"
)

// Repo implements app.Repository.
type Repo struct{ q *gen.Queries }

func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{q: gen.New(pool)} }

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

func (r *Repo) InsertLink(ctx context.Context, userID string, hash []byte, scope domain.Scope, now, expires time.Time) error {
	u, err := uuid.Parse(userID)
	if err != nil {
		return domain.ErrNotFound
	}
	return r.q.InsertLoginLink(ctx, gen.InsertLoginLinkParams{ID: uuid.New(), UserID: u, TokenHash: hash, Scope: string(scope), ExpiresAt: expires, CreatedAt: now})
}

// ConsumeLink marks a matching, unused, unexpired link as used and returns its user id.
// A link of another scope is not touched.
func (r *Repo) ConsumeLink(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (string, error) {
	id, err := r.q.ConsumeLoginLink(ctx, gen.ConsumeLoginLinkParams{TokenHash: hash, Scope: string(scope), UsedAt: pgtype.Timestamptz{Time: now, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrInvalidLink
	}
	return id.String(), err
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

// RecordRequest stores a link request and returns how many requests the same e-mail and the
// same IP made since `since`, this one included.
func (r *Repo) RecordRequest(ctx context.Context, email, ip string, now, since time.Time) (byEmail, byIP int, err error) {
	if err = r.q.InsertLinkRequest(ctx, gen.InsertLinkRequestParams{Email: email, Ip: ip, CreatedAt: now}); err != nil {
		return 0, 0, err
	}
	c, err := r.q.CountLinkRequests(ctx, gen.CountLinkRequestsParams{Email: email, Ip: ip, CreatedAt: since})
	if err != nil {
		return 0, 0, err
	}
	return int(c.ByEmail), int(c.ByIp), nil
}
