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
	Create(ctx context.Context, s domain.Session) error
	// Get returns nil, nil for an unknown id.
	Get(ctx context.Context, id string) (*domain.Session, error)
	// CountSince counts the account's sessions created at or after since.
	CountSince(ctx context.Context, accountID string, since time.Time) (int, error)
}

// Recordings reads the media module's recordings.
type Recordings interface {
	// Playing is the title's ready recording, "" if it has none.
	Playing(ctx context.Context, titleID string) (assetID string, err error)
	// State is a recording's state and title, "" for an unknown one.
	State(ctx context.Context, assetID string) (state string, titleID string, err error)
}
