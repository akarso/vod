package app

import (
	"context"
	"time"

	"github.com/akarso/vod/internal/playback/domain"
)

// StreamURL is a signed prefix for one recording's stream directory:
// every file under it is reachable until TTL runs out.
type StreamURL struct {
	Base string // /stream/<expires>/<sig>/<sid>/<asset_id>/<dir>/
	TTL  time.Duration
}

// MediaURLSigner signs stream links (ADR-004); nginx checks them.
type MediaURLSigner interface {
	Sign(sid, assetID, dir string, now time.Time) (StreamURL, error)
}

// Sessions stores playback sessions.
type Sessions interface {
	// CreateLimited stores s unless the account already has max sessions
	// (of any kind) created at or after since: then ErrLimit. The count
	// and the insert are one step per account, so parallel starts cannot
	// pass the limit together.
	CreateLimited(ctx context.Context, s domain.Session, since time.Time, max int) error
	// CountSince counts the account's sessions created at or after since,
	// without the lock: a cheap early refusal before the real check. A
	// malformed id counts 0 (the gate then refuses it).
	CountSince(ctx context.Context, accountID string, since time.Time) (int, error)
	// Get returns nil, nil for an unknown id.
	Get(ctx context.Context, id string) (*domain.Session, error)
}

// ReadyAsset is a ready recording and its current stream directory, ""
// if it has none.
type ReadyAsset struct{ ID, Dir string }

// Recordings reads the media module's recordings.
type Recordings interface {
	// Playing is the title's ready recording and its current stream
	// directory, "" if it has none.
	Playing(ctx context.Context, titleID string) (assetID, dir string, err error)
	// SessionStream answers whether a session on assetID/dir may renew:
	// the recording is ready, or superseded less than grace ago; the
	// directory is current, or retired less than grace ago. The dates are
	// the database's; a missing one means the grace period is over.
	SessionStream(ctx context.Context, assetID, dir string, grace time.Duration) (StreamAccess, error)
}

// StreamAccess is SessionStream's answer for the recording and the directory.
type StreamAccess struct{ AssetOK, DirOK bool }

// Titles reads the catalog: a viewer only watches published titles.
type Titles interface {
	// Published is false for an unknown or malformed id.
	Published(ctx context.Context, titleID string) (bool, error)
}

// Access is the entitlement module: who may watch which title.
type Access interface {
	// MayWatch: the viewer holds a right or could take one. No write.
	MayWatch(ctx context.Context, accountID, titleID string) (bool, error)
	// GrantFree takes the free right if the title is free; else no-op.
	GrantFree(ctx context.Context, accountID, titleID string) error
	// CanWatch: the viewer holds a valid right now.
	CanWatch(ctx context.Context, accountID, titleID string) (bool, error)
}
