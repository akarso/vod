// Package app holds the identity use cases: magic-link login, sessions, accounts.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/akarso/vod/internal/identity/domain"
)

// Repository is the persistence the use cases need.
type Repository interface {
	UserByEmail(ctx context.Context, email string) (domain.User, error)
	UserByID(ctx context.Context, id string) (domain.User, error)
	EnsureUser(ctx context.Context, email string, kind domain.Kind) (domain.User, error)
	UpsertAdmin(ctx context.Context, email string, role domain.Role) (domain.User, bool, error)
	InsertLink(ctx context.Context, email string, hash []byte, scope domain.Scope, now, expires time.Time) error
	ConsumeLink(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (email string, err error)
	PromoteToRegistered(ctx context.Context, userID string) error
	TouchLastLogin(ctx context.Context, userID string, now time.Time) error
	InsertSession(ctx context.Context, hash []byte, userID string, scope domain.Scope, now, expires time.Time) error
	SessionUser(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (domain.User, error)
	DeleteSession(ctx context.Context, hash []byte) error
	CountRequests(ctx context.Context, email, ip string, since time.Time) (byEmail, byIP, byPair int, err error)
	RecordRequest(ctx context.Context, email, ip string, now time.Time) error
}

// Mailer sends the login e-mail. Composition supplies the implementation (theme + SMTP).
type Mailer interface {
	SendLoginLink(ctx context.Context, to, link string, scope domain.Scope, locale string) error
}

// Locale says in which language the viewer is browsing: the e-mail is written in it and
// the link opens the confirmation page under its URL prefix ("" for the default locale).
type Locale struct {
	Code       string // "" = default locale
	PathPrefix string // "" or "/en"
}

// Options tune the service; zero values mean the defaults noted.
type Options struct {
	BaseURL         string // public origin, no trailing slash
	ViewerAccounts  bool   // viewers may request links (and self-register)
	Clock           func() time.Time
	Log             *slog.Logger
	LinkTTL         time.Duration // 15m
	AdminSessionTTL time.Duration // 8h
	ViewerSessTTL   time.Duration // 30d
	MaxPerPair      int           // 5 per RateWindow, for one e-mail from one IP
	MaxPerEmail     int           // 20 per RateWindow, for one e-mail from anywhere
	MaxPerIP        int           // 20 per RateWindow, for one IP
	RateWindow      time.Duration // 1h
	SendTimeout     time.Duration // 15s
}

// Service is the identity module's application service.
type Service struct {
	repo   Repository
	mailer Mailer
	o      Options
	mu     sync.Mutex // guards closed and wg.Add against Close
	closed bool
	wg     sync.WaitGroup
}

func NewService(r Repository, m Mailer, o Options) *Service {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&o.LinkTTL, 15*time.Minute)
	def(&o.AdminSessionTTL, 8*time.Hour)
	def(&o.ViewerSessTTL, 30*24*time.Hour)
	def(&o.RateWindow, time.Hour)
	def(&o.SendTimeout, 15*time.Second)
	if o.MaxPerPair == 0 {
		o.MaxPerPair = 5
	}
	if o.MaxPerEmail == 0 {
		o.MaxPerEmail = 20
	}
	if o.MaxPerIP == 0 {
		o.MaxPerIP = 20
	}
	return &Service{repo: r, mailer: m, o: o}
}

// Wait blocks until background mails are sent or timed out (tests).
func (s *Service) Wait() { s.wg.Wait() }

// Close stops sending new mails and waits for the ones in flight (graceful shutdown).
// Requests that arrive afterwards are answered as usual but send nothing.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.wg.Wait()
}

// goSend runs fn in the background unless the service is closing.
func (s *Service) goSend(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		fn()
	}()
}

// VerifyPath is the URL path of the page the e-mailed link points to.
func VerifyPath(scope domain.Scope) string {
	if scope == domain.ScopeAdmin {
		return "/admin/login/verify"
	}
	return "/account/login/verify"
}

// RequestLink handles "send me a login link". Apart from a malformed address it always
// returns nil, whether or not a mail was sent: the caller must show the same answer in
// every case (no account enumeration). Over the rate limits nothing is sent.
func (s *Service) RequestLink(ctx context.Context, rawEmail string, scope domain.Scope, ip string, loc Locale) error {
	email, err := domain.NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	now := s.o.Clock()
	// Requests over a limit are neither served nor recorded: an attacker cannot extend a
	// lock-out by hammering, and the table does not grow without bound.
	byEmail, byIP, byPair, err := s.repo.CountRequests(ctx, email, ip, now.Add(-s.o.RateWindow))
	if err != nil {
		return err
	}
	if byPair >= s.o.MaxPerPair || byEmail >= s.o.MaxPerEmail || byIP >= s.o.MaxPerIP {
		s.o.Log.Warn("login link rate limited", "scope", scope, "by_pair", byPair, "by_email", byEmail, "by_ip", byIP)
		return nil
	}
	if err := s.repo.RecordRequest(ctx, email, ip, now); err != nil {
		return err
	}
	ok, err := s.eligible(ctx, email, scope)
	if err != nil || !ok {
		return err
	}
	token, hash := domain.NewToken()
	if err := s.repo.InsertLink(ctx, email, hash, scope, now, now.Add(s.o.LinkTTL)); err != nil {
		return err
	}
	link := s.o.BaseURL + loc.PathPrefix + VerifyPath(scope) + "?token=" + token
	s.goSend(func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.o.SendTimeout)
		defer cancel()
		if err := s.mailer.SendLoginLink(sctx, email, link, scope, loc.Code); err != nil {
			s.o.Log.Error("send login link", "scope", scope, "error", err)
		}
	})
	return nil
}

// eligible decides whether a link may be issued to email for scope. It never creates an
// account: a new viewer account appears only when the link is used (the address is proven).
func (s *Service) eligible(ctx context.Context, email string, scope domain.Scope) (bool, error) {
	u, err := s.repo.UserByEmail(ctx, email)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrNotFound):
		return scope == domain.ScopeViewer && s.o.ViewerAccounts, nil
	default:
		return false, err
	}
	if u.Disabled {
		return false, nil
	}
	if scope == domain.ScopeAdmin {
		return u.IsAdmin(), nil
	}
	return s.o.ViewerAccounts, nil
}

// ConsumeLink exchanges a one-time link token for a session token. A token of the other
// scope, an unknown, used or expired one all give domain.ErrInvalidLink.
func (s *Service) ConsumeLink(ctx context.Context, token string, scope domain.Scope) (sessionToken string, user domain.User, err error) {
	now := s.o.Clock()
	email, err := s.repo.ConsumeLink(ctx, domain.HashToken(token), scope, now)
	if err != nil {
		return "", domain.User{}, err
	}
	if scope == domain.ScopeViewer {
		// Using the link proves the address: create the account or turn a shell into a registered one.
		if user, err = s.repo.EnsureUser(ctx, email, domain.KindRegistered); err != nil {
			return "", domain.User{}, err
		}
		if err := s.repo.PromoteToRegistered(ctx, user.ID); err != nil {
			return "", domain.User{}, err
		}
		user.Kind = domain.KindRegistered
	} else if user, err = s.repo.UserByEmail(ctx, email); err != nil {
		return "", domain.User{}, domain.ErrInvalidLink
	}
	if user.Disabled || (scope == domain.ScopeAdmin && !user.IsAdmin()) {
		return "", domain.User{}, domain.ErrInvalidLink // rights were revoked after the link was issued
	}
	ttl := s.o.ViewerSessTTL
	if scope == domain.ScopeAdmin {
		ttl = s.o.AdminSessionTTL
	}
	sessionToken, shash := domain.NewToken()
	if err := s.repo.InsertSession(ctx, shash, user.ID, scope, now, now.Add(ttl)); err != nil {
		return "", domain.User{}, err
	}
	if err := s.repo.TouchLastLogin(ctx, user.ID, now); err != nil {
		s.o.Log.Warn("touch last login", "error", err)
	}
	return sessionToken, user, nil
}

// SessionTTL is how long a new session of the scope lives (for the cookie).
func (s *Service) SessionTTL(scope domain.Scope) time.Duration {
	if scope == domain.ScopeAdmin {
		return s.o.AdminSessionTTL
	}
	return s.o.ViewerSessTTL
}

// Authenticate returns the user of a session token for the scope.
func (s *Service) Authenticate(ctx context.Context, token string, scope domain.Scope) (domain.User, error) {
	if token == "" {
		return domain.User{}, domain.ErrNoSession
	}
	u, err := s.repo.SessionUser(ctx, domain.HashToken(token), scope, s.o.Clock())
	if err != nil {
		return domain.User{}, err
	}
	if u.Disabled || (scope == domain.ScopeAdmin && !u.IsAdmin()) {
		return domain.User{}, domain.ErrNoSession
	}
	return u, nil
}

// Logout deletes the session server-side.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return s.repo.DeleteSession(ctx, domain.HashToken(token))
}

// EnsureShellUser is for other modules (purchase, access code): the account behind an
// e-mail, created as a shell when it does not exist yet. Needs no viewer-accounts flag.
func (s *Service) EnsureShellUser(ctx context.Context, rawEmail string) (domain.User, error) {
	email, err := domain.NormalizeEmail(rawEmail)
	if err != nil {
		return domain.User{}, err
	}
	return s.repo.EnsureUser(ctx, email, domain.KindShell)
}

// CreateAdmin creates an admin or editor, or gives an existing user that role. Idempotent.
func (s *Service) CreateAdmin(ctx context.Context, rawEmail string, role domain.Role) (domain.User, bool, error) {
	email, err := domain.NormalizeEmail(rawEmail)
	if err != nil {
		return domain.User{}, false, err
	}
	if _, err := domain.ParseRole(string(role)); err != nil {
		return domain.User{}, false, fmt.Errorf("%w: %q", domain.ErrInvalidRole, role)
	}
	return s.repo.UpsertAdmin(ctx, email, role)
}
