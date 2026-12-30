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
}

func NewService(s Sessions, r Recordings, signer MediaURLSigner, now func() time.Time) *Service {
	return &Service{sessions: s, recordings: r, signer: signer, now: now}
}

// StartPreview opens a preview session of the title's ready recording for an
// editor (the caller checks the role).
func (s *Service) StartPreview(ctx context.Context, accountID, titleID string) (Grant, error) {
	now := s.now()
	n, err := s.sessions.CountSince(ctx, accountID, now.Add(-time.Hour))
	if err != nil {
		return Grant{}, err
	}
	if n >= domain.NewSessionsPerHour {
		return Grant{}, ErrLimit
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
	if err := s.sessions.Create(ctx, sess); err != nil {
		return Grant{}, err
	}
	return s.grant(sess, now)
}

// Renew signs a fresh link for the account's session, for the same
// recording and directory, while the session is young enough and its
// recording is still the playing one.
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
	state, dirState, err := s.recordings.SessionStream(ctx, sess.AssetID, sess.StreamDir)
	if err != nil {
		return Grant{}, err
	}
	// A replaced recording's files are deleted. A repack retires the
	// session's directory but keeps it, so the session plays on.
	if state != "ready" || (dirState != "current" && dirState != "retired") {
		return Grant{}, ErrGone
	}
	return s.grant(*sess, now)
}

func (s *Service) grant(sess domain.Session, now time.Time) (Grant, error) {
	u, err := s.signer.Sign(sess.ID, sess.AssetID, sess.StreamDir, now)
	if err != nil {
		return Grant{}, fmt.Errorf("playback: sign: %w", err)
	}
	return Grant{SID: sess.ID, AssetID: sess.AssetID, Stream: u}, nil
}
