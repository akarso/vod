// Package app is part of the entitlement module.
package app

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Repository stores rights. An id that is not a UUID is no right:
// false, nil.
type Repository interface {
	// GrantFreeIfFree stores a free_offer right if the title is free;
	// otherwise, or when the right exists, it does nothing.
	GrantFreeIfFree(ctx context.Context, accountID, titleID string) error
	// Valid reports a right not expired at now; a free_offer one only
	// while the title is free.
	Valid(ctx context.Context, accountID, titleID string, now time.Time) (bool, error)
	TitleFree(ctx context.Context, titleID string) (bool, error)
}

type Service struct {
	repo Repository
	now  func() time.Time
}

func NewService(repo Repository, now func() time.Time) *Service {
	return &Service{repo: repo, now: now}
}

// GrantFree takes the free right for a viewer starting a free title.
func (s *Service) GrantFree(ctx context.Context, accountID, titleID string) error {
	return s.repo.GrantFreeIfFree(ctx, accountID, titleID)
}

// CanWatch reports whether the viewer holds a valid right now.
func (s *Service) CanWatch(ctx context.Context, accountID, titleID string) (bool, error) {
	return s.repo.Valid(ctx, accountID, titleID, s.now())
}

// MayWatch reports whether the viewer holds a right or could take one
// (the title is free). It never writes: pages may ask it freely. No
// account (empty or not a UUID) may not watch, free title or not.
func (s *Service) MayWatch(ctx context.Context, accountID, titleID string) (bool, error) {
	if _, err := uuid.Parse(accountID); err != nil {
		return false, nil
	}
	ok, err := s.CanWatch(ctx, accountID, titleID)
	if err != nil || ok {
		return ok, err
	}
	return s.repo.TitleFree(ctx, titleID)
}
