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
	"github.com/akarso/vod/internal/platform/logx"
)

// Repository is the persistence the use cases need.
type Repository interface {
	UserByEmail(ctx context.Context, email string) (domain.User, error)
	UserByID(ctx context.Context, id string) (domain.User, error)
	EnsureUser(ctx context.Context, email string, kind domain.Kind) (domain.User, error)
	UpsertAdmin(ctx context.Context, email string, role domain.Role) (domain.User, bool, error)
	// InsertLink stores a link; next ("" for none) is where a viewer returns.
	InsertLink(ctx context.Context, email string, hash []byte, scope domain.Scope, now, expires time.Time, next string) error
	ConsumeLink(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (email, next string, err error)
	PromoteToRegistered(ctx context.Context, userID string) error
	TouchLastLogin(ctx context.Context, userID string, now time.Time) error
	InsertSession(ctx context.Context, hash []byte, userID string, scope domain.Scope, now, expires time.Time) error
	SessionUser(ctx context.Context, hash []byte, scope domain.Scope, now time.Time) (domain.User, error)
	DeleteSession(ctx context.Context, hash []byte) error
	CountRequests(ctx context.Context, email, ip string, since time.Time) (byEmail, byIP, byPair int, err error)
	RecordRequest(ctx context.Context, email, ip string, now time.Time) error
	LockRequests(ctx context.Context, email, ip string, wait time.Duration) error
	RecentLink(ctx context.Context, email string, scope domain.Scope, since time.Time) (bool, error)
	MarkLinkSendFailed(ctx context.Context, hash []byte, now time.Time) error
	Purge(ctx context.Context, linksBefore, sessionsBefore, requestsBefore time.Time, limit int) (links, sessions, requests int64, err error)
	// InTx runs fn in one database transaction; an error from fn rolls it back.
	InTx(ctx context.Context, fn func(Repository) error) error
}

// ErrUnavailable means the service cannot take the request right now (shutting down, too
// many mails in flight, or the rate-limit check is saturated); the caller should answer
// 503 and the user may retry. It never depends on the address asked for.
var ErrUnavailable = errors.New("identity: temporarily unavailable")

// ErrBusy is returned by a Repository that could not get its lock in time (or hit a
// deadlock); the service answers ErrUnavailable.
var ErrBusy = errors.New("identity: busy")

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
	BaseURL          string // public origin, no trailing slash
	ViewerAccounts   bool   // viewers may request links (and self-register)
	Clock            func() time.Time
	Log              *slog.Logger
	LinkTTL          time.Duration // 15m
	AdminSessionTTL  time.Duration // 8h
	ViewerSessTTL    time.Duration // 30d
	MaxPerPair       int           // 5 per RateWindow, for one e-mail from one IP
	MaxPerEmail      int           // 20 per RateWindow, for one viewer e-mail from anywhere
	AdminCooldown    time.Duration // 2m: while an unused admin link is this fresh, no further mail goes to the same address
	MaxPerIP         int           // 20 per RateWindow, for one IP
	RateWindow       time.Duration // 1h
	SendTimeout      time.Duration // 8s (below Docker's default 10s stop grace)
	MaxInFlight      int           // 32 viewer mails being sent at once
	MaxInFlightAdmin int           // 8 admin mails at once (a separate pool: viewer traffic cannot starve admin sign-in)
	// Rate-limit transactions at once, per scope; size the database pool well above their sum.
	MaxLimitChecks      int           // 2 for viewers
	MaxLimitChecksAdmin int           // 2 for admin
	GateWait            time.Duration // 250ms: how long a request waits for a limit-check place before 503 (short: a deep queue only delays everyone)
	LockWait            time.Duration // 2s: how long the limit check waits for its locks before 503; at least 1ms
	// In-memory budget per client IP and scope, spent before the gate: a flood from one
	// address is turned away (503) without queuing in front of everyone else. The admin
	// budget is much stricter: a real admin asks for a link a few times an hour.
	PerIPBurst      int     // viewers: 5 requests at once; negative turns the viewer budget off
	PerIPRate       float64 // viewers: 1 request per second after the burst
	PerIPBurstAdmin int     // admin: 3 at once; negative turns the admin budget off
	PerIPRateAdmin  float64 // admin: 1 per minute (1/60 per second) after the burst
}

// Service is the identity module's application service.
type Service struct {
	repo   Repository
	mailer Mailer
	o      Options
	mu     sync.Mutex // guards closed and wg.Add against Close
	closed bool
	wg     sync.WaitGroup
	viewer chan struct{} // in-flight mail slots per scope
	admin  chan struct{}
	gates  map[domain.Scope]chan struct{} // concurrent rate-limit transactions per scope
	perIP  map[domain.Scope]*ipLimiter    // a scope without an entry has no budget
	warns  *logx.Throttle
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
	def(&o.SendTimeout, 8*time.Second)
	if o.MaxPerPair == 0 {
		o.MaxPerPair = 5
	}
	if o.MaxPerEmail == 0 {
		o.MaxPerEmail = 20
	}
	if o.MaxPerIP == 0 {
		o.MaxPerIP = 20
	}
	def(&o.AdminCooldown, 2*time.Minute)
	def(&o.GateWait, 250*time.Millisecond)
	def(&o.LockWait, 2*time.Second)
	o.LockWait = max(o.LockWait, time.Millisecond) // lock_timeout = 0 would mean "wait forever"
	// Also catches NaN and negative rates: a bucket must refill, never drain.
	if !(o.PerIPRate > 0) {
		o.PerIPRate = 1
	}
	if !(o.PerIPRateAdmin > 0) {
		o.PerIPRateAdmin = 1.0 / 60
	}
	for _, p := range []struct {
		v *int
		d int
	}{{&o.MaxInFlight, 32}, {&o.MaxInFlightAdmin, 8}, {&o.MaxLimitChecks, 2}, {&o.MaxLimitChecksAdmin, 2}, {&o.PerIPBurst, 5}, {&o.PerIPBurstAdmin, 3}} {
		if *p.v == 0 {
			*p.v = p.d
		}
	}
	perIP := map[domain.Scope]*ipLimiter{}
	if o.PerIPBurst > 0 {
		perIP[domain.ScopeViewer] = newIPLimiter(o.PerIPRate, o.PerIPBurst, 10000)
	}
	if o.PerIPBurstAdmin > 0 {
		perIP[domain.ScopeAdmin] = newIPLimiter(o.PerIPRateAdmin, o.PerIPBurstAdmin, 10000)
	}
	return &Service{repo: r, mailer: m, o: o, perIP: perIP, warns: &logx.Throttle{Every: 10 * time.Second, Clock: o.Clock},
		viewer: make(chan struct{}, o.MaxInFlight),
		admin:  make(chan struct{}, o.MaxInFlightAdmin),
		gates: map[domain.Scope]chan struct{}{
			domain.ScopeViewer: make(chan struct{}, o.MaxLimitChecks),
			domain.ScopeAdmin:  make(chan struct{}, o.MaxLimitChecksAdmin),
		}}
}

// Wait blocks until background mails are sent or timed out (tests).
func (s *Service) Wait() { s.wg.Wait() }

// Close stops accepting link requests and waits for the mails in flight, at most until ctx
// ends (graceful shutdown; keep the deadline below the orchestrator's stop grace period).
func (s *Service) Close(ctx context.Context) {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		s.o.Log.Warn("identity: shutdown deadline hit with sign-in mails still being sent")
	}
}

func (s *Service) slots(scope domain.Scope) chan struct{} {
	if scope == domain.ScopeAdmin {
		return s.admin
	}
	return s.viewer
}

// hasRoom reports whether a mail of the scope could be sent now. It is asked before
// anything about the address is looked at, so that "no capacity" is the same answer for
// every address; no slot is held while the database work runs.
func (s *Service) hasRoom(scope domain.Scope) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	slots := s.slots(scope)
	return !s.closed && len(slots) < cap(slots)
}

// reserve takes a mail slot for the scope, just before sending. The returned func gives
// the slot back. Admin and viewer slots are separate pools.
func (s *Service) reserve(scope domain.Scope) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	slots := s.slots(scope)
	select {
	case slots <- struct{}{}:
	default:
		return nil, false
	}
	s.wg.Add(1)
	return func() { <-slots; s.wg.Done() }, true
}

// Purge deletes expired links and sessions (kept a day for forensics) and old request
// records, in batches so a long backlog never holds locks for long. Run it from the worker.
func (s *Service) Purge(ctx context.Context) (links, sessions, requests int64, err error) {
	const batch = 1000
	now := s.o.Clock()
	for {
		l, se, r, err := s.repo.Purge(ctx, now.Add(-24*time.Hour), now.Add(-24*time.Hour), now.Add(-2*s.o.RateWindow), batch)
		links, sessions, requests = links+l, sessions+se, requests+r
		if err != nil || (l < batch && se < batch && r < batch) {
			return links, sessions, requests, err
		}
	}
}

// VerifyPath is the URL path of the page the e-mailed link points to.
func VerifyPath(scope domain.Scope) string {
	if scope == domain.ScopeAdmin {
		return "/admin/login/verify"
	}
	return "/account/login/verify"
}

// RequestLink handles "send me a login link". Apart from a malformed address and
// ErrUnavailable (decided without looking at the address) it always returns nil, whether
// or not a mail was sent: the caller must show the same answer in every case (no account
// enumeration). Over the rate limits nothing is sent.
func (s *Service) RequestLink(ctx context.Context, rawEmail string, scope domain.Scope, ip string, loc Locale) error {
	return s.RequestLinkTo(ctx, rawEmail, scope, ip, loc, "")
}

// RequestLinkTo is RequestLink with where to return after sign-in. The
// caller checks next (a player page); an admin link never carries one.
func (s *Service) RequestLinkTo(ctx context.Context, rawEmail string, scope domain.Scope, ip string, loc Locale, next string) error {
	if scope == domain.ScopeAdmin {
		next = ""
	}
	email, err := domain.NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	if !s.hasRoom(scope) {
		return ErrUnavailable
	}
	if l := s.perIP[scope]; l != nil && !l.allow(ip, s.o.Clock()) {
		s.warn(scope, "login link requests over the per-IP budget; answering 503")
		return ErrUnavailable
	}
	token, hash, err := s.check(ctx, email, scope, ip, next)
	if err != nil || token == "" {
		return err
	}
	release, ok := s.reserve(scope)
	if !ok {
		// The pool filled up (or shutdown began) during the check. Refusing now would tell
		// that this address gets links, so answer as sent; the next request may mail again.
		s.warn(scope, "sign-in mail slots filled during the limit check; no mail sent")
		s.unsent(hash) // nobody holds this token (it was never sent); marked only to free the cooldown
		return nil
	}
	link := s.o.BaseURL + loc.PathPrefix + VerifyPath(scope) + "?token=" + token
	go func() {
		defer release()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.o.SendTimeout)
		defer cancel()
		if err := s.mailer.SendLoginLink(sctx, email, link, scope, loc.Code); err != nil {
			s.o.Log.Error("send login link", "scope", scope, "error", err)
			s.unsent(hash) // a mail that may not have arrived must not hold the admin cooldown
		}
	}()
	return nil
}

// check runs issue inside a limit-check place of the scope, given back however issue ends.
func (s *Service) check(ctx context.Context, email string, scope domain.Scope, ip, next string) (token string, hash []byte, err error) {
	leave, err := s.enterGate(ctx, scope)
	if err != nil {
		return "", nil, err
	}
	defer leave()
	return s.issue(ctx, email, scope, ip, next, s.o.Clock())
}

// enterGate waits up to GateWait for a limit-check place of the scope. A full gate is
// ErrUnavailable: it depends only on load, never on the address.
func (s *Service) enterGate(ctx context.Context, scope domain.Scope) (leave func(), err error) {
	gate := s.gates[scope]
	leave = func() { <-gate }
	select {
	case gate <- struct{}{}:
		return leave, nil
	default:
	}
	wait := time.NewTimer(s.o.GateWait)
	defer wait.Stop()
	select {
	case gate <- struct{}{}:
		return leave, nil
	case <-wait.C:
		s.warn(scope, "login link rate limit check is saturated; answering 503")
		return nil, ErrUnavailable
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// issue checks the rate limits, records the request and, when the address may get a link,
// stores one; all in one transaction under locks on the e-mail and the IP, so parallel
// requests see each other (limits and the admin cooldown hold under concurrency). It
// returns an empty token when nothing is to be sent. Requests over a limit are not
// recorded, so hammering neither extends a lock-out nor grows the table.
func (s *Service) issue(ctx context.Context, email string, scope domain.Scope, ip, next string, now time.Time) (token string, hash []byte, err error) {
	err = s.repo.InTx(ctx, func(tx Repository) error {
		if err := tx.LockRequests(ctx, email, ip, s.o.LockWait); err != nil {
			return err
		}
		byEmail, byIP, byPair, err := tx.CountRequests(ctx, email, ip, now.Add(-s.o.RateWindow))
		if err != nil {
			return err
		}
		// No per-address cap for admin sign-in: strangers rotating addresses could use it up
		// and lock the admin out. Their mail volume is bounded by AdminCooldown instead.
		overEmail := scope == domain.ScopeViewer && byEmail >= s.o.MaxPerEmail
		if byPair >= s.o.MaxPerPair || overEmail || byIP >= s.o.MaxPerIP {
			s.warn(scope, "login link rate limited", "by_pair", byPair, "by_email", byEmail, "by_ip", byIP)
			return nil
		}
		if err := tx.RecordRequest(ctx, email, ip, now); err != nil {
			return err
		}
		if ok, err := eligible(ctx, tx, email, scope, s.o.ViewerAccounts); err != nil || !ok {
			return err
		}
		if scope == domain.ScopeAdmin {
			// A fresh unused link is already in the admin's mailbox (maybe sent for a stranger's
			// request: links work for whoever holds them). Another mail would only add spam.
			if recent, err := tx.RecentLink(ctx, email, scope, now.Add(-s.o.AdminCooldown)); err != nil || recent {
				return err
			}
		}
		t, h := domain.NewToken()
		if err := tx.InsertLink(ctx, email, h, scope, now, now.Add(s.o.LinkTTL), next); err != nil {
			return err
		}
		token, hash = t, h
		return nil
	})
	if errors.Is(err, ErrBusy) {
		s.warn(scope, "login link rate limit locks busy; answering 503")
		return "", nil, ErrUnavailable
	}
	if err != nil {
		return "", nil, err
	}
	return token, hash, nil
}

// unsent marks a link whose mail failed (or timed out: it may still have been delivered,
// so the link is kept), so the cooldown lets the next request send a fresh mail.
func (s *Service) unsent(hash []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.repo.MarkLinkSendFailed(ctx, hash, s.o.Clock()); err != nil {
		s.o.Log.Error("mark login link send failed", "error", err)
	}
}

// eligible decides whether a link may be issued to email for scope. It never creates an
// account: a new viewer account appears only when the link is used (the address is proven).
func eligible(ctx context.Context, repo Repository, email string, scope domain.Scope, viewerAccounts bool) (bool, error) {
	u, err := repo.UserByEmail(ctx, email)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrNotFound):
		return scope == domain.ScopeViewer && viewerAccounts, nil
	default:
		return false, err
	}
	if u.Disabled {
		return false, nil
	}
	if scope == domain.ScopeAdmin {
		return u.IsAdmin(), nil
	}
	return viewerAccounts, nil
}

// ConsumeLink exchanges a one-time link token for a session token. A token of the other
// scope, an unknown, used or expired one, or one whose account is disabled or lost its
// rights all give domain.ErrInvalidLink. Everything happens in one transaction: a failure
// midway leaves the link unspent and the account untouched.
func (s *Service) ConsumeLink(ctx context.Context, token string, scope domain.Scope) (sessionToken string, user domain.User, err error) {
	sessionToken, user, _, err = s.ConsumeLinkNext(ctx, token, scope)
	return sessionToken, user, err
}

// ConsumeLinkNext is ConsumeLink that also returns where the link was asked
// to return ("" for none; the caller checks it again before redirecting).
func (s *Service) ConsumeLinkNext(ctx context.Context, token string, scope domain.Scope) (sessionToken string, user domain.User, next string, err error) {
	now := s.o.Clock()
	ttl := s.o.ViewerSessTTL
	if scope == domain.ScopeAdmin {
		ttl = s.o.AdminSessionTTL
	}
	sessionToken, shash := domain.NewToken()
	err = s.repo.InTx(ctx, func(tx Repository) error {
		email, n, err := tx.ConsumeLink(ctx, domain.HashToken(token), scope, now)
		if err != nil {
			return err
		}
		next = n
		if scope == domain.ScopeViewer {
			// Using the link proves the address: create the account (or find the shell).
			if user, err = tx.EnsureUser(ctx, email, domain.KindRegistered); err != nil {
				return err
			}
		} else if user, err = tx.UserByEmail(ctx, email); err != nil {
			return domain.ErrInvalidLink
		}
		if user.Disabled || (scope == domain.ScopeAdmin && !user.IsAdmin()) {
			return domain.ErrInvalidLink // rights were revoked after the link was issued
		}
		if scope == domain.ScopeViewer && user.Kind != domain.KindRegistered {
			if err := tx.PromoteToRegistered(ctx, user.ID); err != nil {
				return err
			}
			user.Kind = domain.KindRegistered
		}
		return tx.InsertSession(ctx, shash, user.ID, scope, now, now.Add(ttl))
	})
	if errors.Is(err, ErrBusy) { // a deadlock with a parallel use of the same link: retry
		return "", domain.User{}, "", ErrUnavailable
	}
	if err != nil {
		return "", domain.User{}, "", err
	}
	if err := s.repo.TouchLastLogin(ctx, user.ID, now); err != nil { // bookkeeping: never fails a sign-in
		s.o.Log.Warn("touch last login", "error", err)
	}
	return sessionToken, user, next, nil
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
