package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/akarso/vod/internal/playback/domain"
)

var (
	// ErrNoRecording: the title has no ready recording.
	ErrNoRecording = errors.New("playback: no ready recording")
	// ErrForbidden: no such session for this account (unknown, someone
	// else's, another kind: not told apart, so a sid reveals nothing).
	ErrForbidden = errors.New("playback: forbidden")
	// ErrGone: the session is too old or its recording is no longer playing;
	// the player has to start again.
	ErrGone = errors.New("playback: session gone")
	// ErrLimit: too many new sessions for the account in the last hour.
	ErrLimit = errors.New("playback: too many sessions")
	// ErrBusy: the account's lock was not free in time (many starts at
	// once, or a stalled holder). It is ErrLimit to the client; the server
	// logs it.
	ErrBusy = fmt.Errorf("%w: account lock busy", ErrLimit)
)

// Grant is what a player needs to fetch one recording's stream.
type Grant struct {
	SID     string
	AssetID string
	Stream  StreamURL
}

// Service opens playback sessions and renews their links.
type Service struct {
	sessions   Sessions
	recordings Recordings
	signer     MediaURLSigner
	now        func() time.Time
	grace      time.Duration
	titles     Titles // nil: no viewer sessions (WithViewers)
	access     Access
}

// NewService builds the service; grace is how long a session renews after
// its recording is replaced or its directory retired.
func NewService(s Sessions, r Recordings, signer MediaURLSigner, now func() time.Time, grace time.Duration) *Service {
	return &Service{sessions: s, recordings: r, signer: signer, now: now, grace: grace}
}

// StartPreview opens a preview session of the title's ready recording for an
// editor (the caller checks the role).
func (s *Service) StartPreview(ctx context.Context, accountID, titleID string) (Grant, error) {
	now := s.now()
	if err := s.underLimit(ctx, accountID, now); err != nil {
		return Grant{}, err
	}
	asset, dir, err := s.recordings.Playing(ctx, titleID)
	if err != nil {
		return Grant{}, err
	}
	if asset == "" || dir == "" {
		return Grant{}, ErrNoRecording
	}
	sess := domain.Session{
		ID: domain.NewSessionID(), Kind: domain.KindPreview, AccountID: accountID, TitleID: titleID,
		AssetID: asset, StreamDir: dir, CreatedAt: now,
	}
	if err := s.sessions.CreateLimited(ctx, sess, now.Add(-time.Hour), domain.NewSessionsPerHour); err != nil {
		return Grant{}, err
	}
	return s.grant(sess, now)
}

// Renew signs a fresh link for the account's session, for the same
// recording and directory, while the session is young enough and its
// recording and directory are given out or within the grace period.
func (s *Service) Renew(ctx context.Context, accountID string, kind domain.Kind, sid string) (Grant, error) {
	if !domain.ValidSessionID(sid) {
		return Grant{}, ErrForbidden
	}
	sess, err := s.sessions.Get(ctx, sid)
	if err != nil {
		return Grant{}, err
	}
	if sess == nil || sess.AccountID != accountID || sess.Kind != kind {
		return Grant{}, ErrForbidden
	}
	now := s.now()
	if now.Sub(sess.CreatedAt) > domain.SessionMaxAge {
		return Grant{}, ErrGone
	}
	if sess.Kind == domain.KindViewer {
		if err := s.renewViewer(ctx, *sess); err != nil {
			return Grant{}, err
		}
	}
	// A replaced recording and a retired directory are kept for the grace
	// period (the sweep deletes them later), so the session plays on.
	acc, err := s.recordings.SessionStream(ctx, sess.AssetID, sess.StreamDir, s.grace)
	if err != nil {
		return Grant{}, err
	}
	if !acc.AssetOK || !acc.DirOK {
		return Grant{}, ErrGone
	}
	return s.grant(*sess, now)
}

// underLimit refuses early, without the lock, an account already at the
// hourly limit; CreateLimited stays the real check.
func (s *Service) underLimit(ctx context.Context, accountID string, now time.Time) error {
	n, err := s.sessions.CountSince(ctx, accountID, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	if n >= domain.NewSessionsPerHour {
		return ErrLimit
	}
	return nil
}

func (s *Service) grant(sess domain.Session, now time.Time) (Grant, error) {
	u, err := s.signer.Sign(sess.ID, sess.AssetID, sess.StreamDir, now)
	if err != nil {
		return Grant{}, fmt.Errorf("playback: sign: %w", err)
	}
	return Grant{SID: sess.ID, AssetID: sess.AssetID, Stream: u}, nil
}
