package app

import (
	"context"
	"errors"
	"time"

	"github.com/akarso/vod/internal/playback/domain"
)

// ErrNotFound: the title is not published (or does not exist).
var ErrNotFound = errors.New("playback: title not found")

// Reason is why a viewer may or may not watch a title. Pages and the
// session start share it, so they cannot disagree.
type Reason string

const (
	ReasonOK          Reason = "ok"
	ReasonNotFound    Reason = "not_found"
	ReasonNoRecording Reason = "no_recording"
	ReasonNoAccess    Reason = "no_access"
)

// WithViewers turns on viewer sessions. Without it every viewer call is
// ErrForbidden.
func (s *Service) WithViewers(t Titles, a Access) *Service {
	s.titles, s.access = t, a
	return s
}

func (s *Service) viewers() bool { return s.titles != nil && s.access != nil }

// WatchGate answers whether the viewer may watch the title now, in the
// order published → recording → right. It writes nothing.
func (s *Service) WatchGate(ctx context.Context, accountID, titleID string) (Reason, error) {
	g, err := s.gate(ctx, accountID, titleID)
	return g.Reason, err
}

// gateResult carries the recording read with the decision, so a session
// opens on the very recording the gate saw.
type gateResult struct {
	Reason       Reason
	AssetID, Dir string
}

func (s *Service) gate(ctx context.Context, accountID, titleID string) (gateResult, error) {
	if !s.viewers() {
		return gateResult{}, ErrForbidden
	}
	pub, err := s.titles.Published(ctx, titleID)
	if err != nil {
		return gateResult{}, err
	}
	if !pub {
		return gateResult{Reason: ReasonNotFound}, nil
	}
	asset, dir, err := s.recordings.Playing(ctx, titleID)
	if err != nil {
		return gateResult{}, err
	}
	if asset == "" || dir == "" {
		return gateResult{Reason: ReasonNoRecording}, nil
	}
	may, err := s.access.MayWatch(ctx, accountID, titleID)
	if err != nil {
		return gateResult{}, err
	}
	if !may {
		return gateResult{Reason: ReasonNoAccess}, nil
	}
	return gateResult{Reason: ReasonOK, AssetID: asset, Dir: dir}, nil
}

// StartViewer opens a viewer session: the gate, then the free right is
// taken (a no-op for a held right) and checked, then the session is
// stored under the hourly limit.
func (s *Service) StartViewer(ctx context.Context, accountID, titleID string) (Grant, error) {
	if !s.viewers() {
		return Grant{}, ErrForbidden
	}
	if err := s.underLimit(ctx, accountID, s.now()); err != nil {
		return Grant{}, err
	}
	g, err := s.gate(ctx, accountID, titleID)
	if err != nil {
		return Grant{}, err
	}
	switch g.Reason {
	case ReasonNotFound:
		return Grant{}, ErrNotFound
	case ReasonNoRecording:
		return Grant{}, ErrNoRecording
	case ReasonNoAccess:
		return Grant{}, ErrForbidden
	}
	if err := s.access.GrantFree(ctx, accountID, titleID); err != nil {
		return Grant{}, err
	}
	// The switch may have gone off between the gate and the grant.
	if err := s.checkViewer(ctx, accountID, titleID); err != nil {
		return Grant{}, err
	}
	now := s.now()
	sess := domain.Session{
		ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: accountID, TitleID: titleID,
		AssetID: g.AssetID, StreamDir: g.Dir, CreatedAt: now,
	}
	if err := s.sessions.CreateLimited(ctx, sess, now.Add(-time.Hour), domain.NewSessionsPerHour); err != nil {
		return Grant{}, err
	}
	return s.grant(sess, now)
}

// checkViewer: the viewer holds a valid right now. Renew also asks it.
func (s *Service) checkViewer(ctx context.Context, accountID, titleID string) error {
	ok, err := s.access.CanWatch(ctx, accountID, titleID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

// renewViewer: a viewer session renews only while its title is published
// and the viewer still holds a right.
func (s *Service) renewViewer(ctx context.Context, sess domain.Session) error {
	if !s.viewers() {
		return ErrForbidden
	}
	pub, err := s.titles.Published(ctx, sess.TitleID)
	if err != nil {
		return err
	}
	if !pub {
		return ErrForbidden
	}
	return s.checkViewer(ctx, sess.AccountID, sess.TitleID)
}
