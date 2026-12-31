// Package postgres stores viewers' rights to titles.
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/entitlement/adapters/postgres/gen"
	"github.com/akarso/vod/internal/entitlement/app"
)

var _ app.Repository = (*Repo)(nil)

// Repo implements app.Repository.
type Repo struct{ q *gen.Queries }

func New(pool *pgxpool.Pool) *Repo { return &Repo{q: gen.New(pool)} }

func (r *Repo) GrantFreeIfFree(ctx context.Context, accountID, titleID string) error {
	a, t, ok := parse(accountID, titleID)
	if !ok {
		return nil
	}
	if err := r.q.GrantFreeIfFree(ctx, gen.GrantFreeIfFreeParams{ID: uuid.New(), AccountID: a, TitleID: t}); err != nil {
		return fmt.Errorf("entitlement: grant free: %w", err)
	}
	return nil
}

func (r *Repo) Valid(ctx context.Context, accountID, titleID string, now time.Time) (bool, error) {
	a, t, ok := parse(accountID, titleID)
	if !ok {
		return false, nil
	}
	v, err := r.q.Valid(ctx, gen.ValidParams{AccountID: a, TitleID: t, Now: now})
	if err != nil {
		return false, fmt.Errorf("entitlement: valid: %w", err)
	}
	return v, nil
}

func (r *Repo) TitleFree(ctx context.Context, titleID string) (bool, error) {
	t, err := uuid.Parse(titleID)
	if err != nil {
		return false, nil
	}
	v, err := r.q.TitleFree(ctx, t)
	if err != nil {
		return false, fmt.Errorf("entitlement: title free: %w", err)
	}
	return v, nil
}

func parse(accountID, titleID string) (a, t uuid.UUID, ok bool) {
	a, err1 := uuid.Parse(accountID)
	t, err2 := uuid.Parse(titleID)
	return a, t, err1 == nil && err2 == nil
}
