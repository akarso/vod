package app_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/identity/adapters/postgres"
	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

type sent struct {
	to, link string
	scope    domain.Scope
	locale   string
}

type fakeMailer struct {
	mu   sync.Mutex
	sent []sent
	err  error
}

func (f *fakeMailer) SendLoginLink(_ context.Context, to, link string, scope domain.Scope, locale string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sent{to, link, scope, locale})
	return f.err
}

func (f *fakeMailer) all() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sent(nil), f.sent...)
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newSvc(t *testing.T, mut func(*app.Options)) (*app.Service, *fakeMailer, *clock) {
	t.Helper()
	pool := testdb.New(t)
	m := &fakeMailer{}
	c := &clock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	o := app.Options{BaseURL: "https://vod.example.pl", Clock: c.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if mut != nil {
		mut(&o)
	}
	return app.NewService(postgres.NewRepo(pool), m, o), m, c
}

func tokenOf(t *testing.T, link string) string {
	t.Helper()
	_, tok, ok := strings.Cut(link, "?token=")
	if !ok || tok == "" {
		t.Fatalf("no token in %q", link)
	}
	return tok
}

func TestAdminLoginHappyPath(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, nil)
	if _, created, err := s.CreateAdmin(ctx, "Admin@Example.pl", domain.RoleAdmin); err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	if err := s.RequestLink(ctx, " admin@example.PL ", domain.ScopeAdmin, "1.1.1.1", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	mails := m.all()
	if len(mails) != 1 || mails[0].to != "admin@example.pl" || mails[0].scope != domain.ScopeAdmin || !strings.HasPrefix(mails[0].link, "https://vod.example.pl/admin/login/verify?token=") {
		t.Fatalf("mails = %+v", mails)
	}
	sess, user, err := s.ConsumeLink(ctx, tokenOf(t, mails[0].link), domain.ScopeAdmin)
	if err != nil || user.Role != domain.RoleAdmin {
		t.Fatalf("consume: %v %+v", err, user)
	}
	got, err := s.Authenticate(ctx, sess, domain.ScopeAdmin)
	if err != nil || got.Email != "admin@example.pl" {
		t.Fatalf("authenticate: %v %+v", err, got)
	}
	// the admin session is not a viewer session
	if _, err := s.Authenticate(ctx, sess, domain.ScopeViewer); !errors.Is(err, domain.ErrNoSession) {
		t.Fatalf("admin session accepted as viewer: %v", err)
	}
	if err := s.Logout(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, sess, domain.ScopeAdmin); !errors.Is(err, domain.ErrNoSession) {
		t.Fatalf("logout must invalidate the session server-side: %v", err)
	}
}

func TestLinkIsOneTimeAndExpires(t *testing.T) {
	ctx := context.Background()
	s, m, c := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{})
	s.Wait()
	tok := tokenOf(t, m.all()[0].link)
	if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeAdmin); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeAdmin); !errors.Is(err, domain.ErrInvalidLink) {
		t.Fatalf("second use: %v", err)
	}
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{})
	s.Wait()
	tok2 := tokenOf(t, m.all()[1].link)
	c.now = c.now.Add(16 * time.Minute)
	if _, _, err := s.ConsumeLink(ctx, tok2, domain.ScopeAdmin); !errors.Is(err, domain.ErrInvalidLink) {
		t.Fatalf("expired link accepted: %v", err)
	}
	if _, _, err := s.ConsumeLink(ctx, "garbage", domain.ScopeAdmin); !errors.Is(err, domain.ErrInvalidLink) {
		t.Fatalf("garbage token: %v", err)
	}
}

func TestWrongScopeLinkIsRejectedAndNotBurned(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, func(o *app.Options) { o.ViewerAccounts = true })
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeViewer, "ip", app.Locale{}) // admin may also be a viewer
	s.Wait()
	tok := tokenOf(t, m.all()[0].link)
	if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeAdmin); !errors.Is(err, domain.ErrInvalidLink) {
		t.Fatalf("viewer link must not open an admin session: %v", err)
	}
	if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeViewer); err != nil {
		t.Fatalf("the link must survive the wrong-scope attempt: %v", err)
	}
}

func TestNoLinkForNonAdminOrUnknownAndSameAnswer(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, nil) // viewer accounts off
	_, _ = s.EnsureShellUser(ctx, "guest@x.pl")
	for _, addr := range []string{"nobody@x.pl", "guest@x.pl"} {
		if err := s.RequestLink(ctx, addr, domain.ScopeAdmin, "ip", app.Locale{}); err != nil {
			t.Fatalf("%s: must look like success, got %v", addr, err)
		}
	}
	// viewer scope with the flag off: nothing, also silently
	if err := s.RequestLink(ctx, "guest@x.pl", domain.ScopeViewer, "ip", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if n := len(m.all()); n != 0 {
		t.Fatalf("%d mails sent, want 0", n)
	}
	if err := s.RequestLink(ctx, "not an email", domain.ScopeAdmin, "ip", app.Locale{}); !errors.Is(err, domain.ErrInvalidEmail) {
		t.Fatalf("malformed address: %v", err)
	}
}

func TestViewerSelfRegistrationBehindFlag(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, func(o *app.Options) { o.ViewerAccounts = true })
	if err := s.RequestLink(ctx, "new@x.pl", domain.ScopeViewer, "ip", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	mails := m.all()
	if len(mails) != 1 || !strings.Contains(mails[0].link, "/account/login/verify?token=") {
		t.Fatalf("mails = %+v", mails)
	}
	sess, u, err := s.ConsumeLink(ctx, tokenOf(t, mails[0].link), domain.ScopeViewer)
	if err != nil || u.Kind != domain.KindRegistered || u.Role != "" {
		t.Fatalf("%v %+v", err, u)
	}
	if _, err := s.Authenticate(ctx, sess, domain.ScopeViewer); err != nil {
		t.Fatal(err)
	}
	// a viewer cannot get an admin link
	_ = s.RequestLink(ctx, "new@x.pl", domain.ScopeAdmin, "ip", app.Locale{})
	s.Wait()
	if len(m.all()) != 1 {
		t.Fatal("non-admin got an admin link")
	}
}

func TestRateLimits(t *testing.T) {
	ctx := context.Background()
	s, m, c := newSvc(t, func(o *app.Options) { o.PerIPBurst, o.PerIPBurstAdmin = -1, -1 /* the database limits are under test */ })
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	for i := 0; i < 8; i++ {
		if err := s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "9.9.9.9", app.Locale{}); err != nil {
			t.Fatal(err)
		}
		s.Wait()
		c.now = c.now.Add(3 * time.Minute) // past the admin cooldown, inside the rate window
	}
	if n := len(m.all()); n != 5 {
		t.Fatalf("pair limit: %d mails, want 5", n)
	}
	c.now = c.now.Add(61 * time.Minute) // window passes
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "9.9.9.9", app.Locale{})
	s.Wait()
	if n := len(m.all()); n != 6 {
		t.Fatalf("after the window: %d mails, want 6", n)
	}
}

func TestIPRateLimitAcrossEmails(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, func(o *app.Options) { o.PerIPBurst, o.PerIPBurstAdmin = -1, -1 /* the database limits are under test */ })
	for i := 0; i < 25; i++ {
		addr := "u" + strings.Repeat("a", i) + "@x.pl"
		_, _, _ = s.CreateAdmin(ctx, addr, domain.RoleAdmin)
		_ = s.RequestLink(ctx, addr, domain.ScopeAdmin, "8.8.8.8", app.Locale{})
	}
	s.Wait()
	if n := len(m.all()); n != 20 {
		t.Fatalf("per-IP limit: %d mails, want 20", n)
	}
}

func TestRevokedAdminCannotUseIssuedLinkOrSession(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{})
	s.Wait()
	sess, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET role = NULL WHERE email = 'a@x.pl'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, sess, domain.ScopeAdmin); !errors.Is(err, domain.ErrNoSession) {
		t.Fatalf("revoked admin kept the session: %v", err)
	}
}

func TestCreateAdminIsIdempotentAndValidates(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newSvc(t, nil)
	_, created, _ := s.CreateAdmin(ctx, "a@x.pl", domain.RoleEditor)
	u, created2, err := s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	if !created || created2 || err != nil || u.Role != domain.RoleAdmin {
		t.Fatalf("created=%v created2=%v err=%v role=%v", created, created2, err, u.Role)
	}
	if _, _, err := s.CreateAdmin(ctx, "a@x.pl", "root"); !errors.Is(err, domain.ErrInvalidRole) {
		t.Fatalf("bad role: %v", err)
	}
	if _, _, err := s.CreateAdmin(ctx, "nope", domain.RoleAdmin); !errors.Is(err, domain.ErrInvalidEmail) {
		t.Fatalf("bad email: %v", err)
	}
}

func TestEnsureShellUserIsIdempotentAndKeepsExistingKind(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newSvc(t, nil)
	a, err := s.EnsureShellUser(ctx, "G@x.pl")
	if err != nil || a.Kind != domain.KindShell {
		t.Fatalf("%v %+v", err, a)
	}
	b, _ := s.EnsureShellUser(ctx, "g@x.pl")
	if a.ID != b.ID {
		t.Fatal("one e-mail must be one account")
	}
	adm, _, _ := s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	again, _ := s.EnsureShellUser(ctx, "boss@x.pl")
	if again.ID != adm.ID || again.Role != domain.RoleAdmin {
		t.Fatalf("EnsureShellUser must not downgrade: %+v", again)
	}
}

func TestLinkCarriesLocaleAndPrefix(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{Code: "en", PathPrefix: "/en"})
	s.Wait()
	got := m.all()[0]
	if got.locale != "en" || !strings.HasPrefix(got.link, "https://vod.example.pl/en/admin/login/verify?token=") {
		t.Fatalf("%+v", got)
	}
}

func TestAdminCooldownKeepsAStrangersFloodToOneMail(t *testing.T) {
	ctx := context.Background()
	s, m, c := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	for i := 0; i < 30; i++ {
		_ = s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "6.6.6.6", app.Locale{})
	}
	s.Wait()
	if n := len(m.all()); n != 1 {
		t.Fatalf("a stranger got %d mails into the admin's inbox, want 1 (cooldown)", n)
	}
	// the admin asks from elsewhere inside the cooldown: no new mail, but the one sent works for them
	_ = s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "7.7.7.7", app.Locale{})
	s.Wait()
	if len(m.all()) != 1 {
		t.Fatal("cooldown must suppress a second mail")
	}
	if _, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeAdmin); err != nil {
		t.Fatalf("the mail already in the inbox must sign the admin in: %v", err)
	}
	c.now = c.now.Add(3 * time.Minute)
	_ = s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "7.7.7.7", app.Locale{})
	s.Wait()
	if len(m.all()) != 2 {
		t.Fatal("after the cooldown a new request must send a mail")
	}
}

func TestOverLimitRequestsAreNotRecorded(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", PerIPBurst: -1, PerIPBurstAdmin: -1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	for i := 0; i < 50; i++ {
		_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "1.1.1.1", app.Locale{})
	}
	s.Wait()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM link_requests`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("recorded %d requests (err %v), want only the 5 served", n, err)
	}
}

func TestViewerAccountCreatedOnlyWhenLinkIsUsed(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_ = s.RequestLink(ctx, "stranger@x.pl", domain.ScopeViewer, "ip", app.Locale{})
	s.Wait()
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	if n != 0 {
		t.Fatalf("requesting a link created %d account(s) for an unproven address", n)
	}
	_, u, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeViewer)
	if err != nil || u.Kind != domain.KindRegistered {
		t.Fatalf("%v %+v", err, u)
	}
}

func TestShellUserBecomesRegisteredOnFirstSignIn(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	shell, _ := s.EnsureShellUser(ctx, "guest@x.pl")
	_ = s.RequestLink(ctx, "guest@x.pl", domain.ScopeViewer, "ip", app.Locale{})
	s.Wait()
	_, u, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeViewer)
	if err != nil || u.ID != shell.ID || u.Kind != domain.KindRegistered {
		t.Fatalf("%v %+v (shell %+v)", err, u, shell)
	}
	var kind string
	_ = pool.QueryRow(ctx, `SELECT kind FROM users WHERE id = $1`, shell.ID).Scan(&kind)
	if kind != "registered" {
		t.Fatalf("stored kind = %q", kind)
	}
}

func TestConcurrentConsumeGivesExactlyOneSession(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	_ = s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{})
	s.Wait()
	tok := tokenOf(t, m.all()[0].link)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeAdmin); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d sessions from one link, want exactly 1", ok)
	}
}

func TestRequestAfterCloseIsRefusedNotSilentlyDropped(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	s.Close(ctx)
	if err := s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{}); !errors.Is(err, app.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable (the user must be told to retry)", err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM login_links) + (SELECT count(*) FROM link_requests)`).Scan(&n)
	if n != 0 || len(m.all()) != 0 {
		t.Fatalf("a refused request left %d rows / %d mails behind", n, len(m.all()))
	}
}

func TestCloseStopsWaitingAtTheDeadline(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	block := make(chan struct{})
	s := app.NewService(postgres.NewRepo(pool), blockingMailer{block}, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	if err := s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	dctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	s.Close(dctx) // the mail is stuck: Close must give up at the deadline, not wait for SendTimeout
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Close blocked for %v", time.Since(start))
	}
	close(block)
	s.Wait()
}

type blockingMailer struct{ release chan struct{} }

func (b blockingMailer) SendLoginLink(context.Context, string, string, domain.Scope, string) error {
	<-b.release
	return nil
}

func TestFullSlotsGiveTheSameAnswerForEveryAddress(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	block := make(chan struct{})
	s := app.NewService(postgres.NewRepo(pool), blockingMailer{block}, app.Options{BaseURL: "https://x", ViewerAccounts: true, MaxInFlight: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _, _ = s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	if err := s.RequestLink(ctx, "taker@x.pl", domain.ScopeViewer, "ip1", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	// viewer slots are full: an address that would get a mail and one that would not look the same
	e1 := s.RequestLink(ctx, "fresh@x.pl", domain.ScopeViewer, "ip2", app.Locale{})
	e2 := s.RequestLink(ctx, "taker@x.pl", domain.ScopeViewer, "ip3", app.Locale{})
	if !errors.Is(e1, app.ErrUnavailable) || !errors.Is(e2, app.ErrUnavailable) {
		t.Fatalf("answers %v / %v, want ErrUnavailable for both", e1, e2)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM link_requests WHERE email = 'fresh@x.pl'`).Scan(&n)
	if n != 0 {
		t.Fatal("a refused request must not use up the rate budget")
	}
	// admin sign-in has its own slots
	if err := s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "ip4", app.Locale{}); err != nil {
		t.Fatalf("viewer saturation blocked admin sign-in: %v", err)
	}
	close(block)
	s.Wait()
}

// smallPool is a pool of n connections on the database of pool: the smallest pool pgxpool
// opens by default is 4, and the limit checks must leave room in it for the rest of the site.
func smallPool(t *testing.T, pool *pgxpool.Pool, n int32) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config().Copy()
	cfg.MaxConns = n
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// waitForLockWaiters polls pg_locks, over a connection of its own (the pool under test
// may be full), until n advisory-lock requests are waiting.
func waitForLockWaiters(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d lock waiters after 5s, want %d", waiting, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFloodDoesNotStarveTheDatabasePool(t *testing.T) {
	ctx := context.Background()
	pool := smallPool(t, testdb.New(t), 4)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}) // real limits
	// Someone holds the victim's lock (a slow transaction): every request for that address queues behind it.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := postgres.HoldEmailLock(ctx, holder, "victim@x.pl"); err != nil {
		t.Fatal(err)
	}
	const n = 150
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.RequestLink(ctx, "victim@x.pl", domain.ScopeViewer, fmt.Sprintf("10.%d.%d.1", i/250, i%250), app.Locale{}) // past the per-IP budget
		}()
	}
	waitForLockWaiters(t, pool, 2) // the viewer gate is full of requests stuck on the lock
	start := time.Now()
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var one int
	if err := pool.QueryRow(pctx, `SELECT 1`).Scan(&one); err != nil || time.Since(start) > time.Second {
		t.Fatalf("the rest of the app could not get a connection during the flood: %v after %v", err, time.Since(start))
	}
	wg.Wait() // waiters give up at the gate or at lock_timeout, never hang
	close(errs)
	for err := range errs {
		if !errors.Is(err, app.ErrUnavailable) {
			t.Fatalf("a request stuck behind the lock got %v, want ErrUnavailable (503, retry)", err)
		}
	}
	_ = holder.Rollback(ctx)
	s.Wait()
	var recorded int
	_ = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM link_requests) + (SELECT count(*) FROM login_links)`).Scan(&recorded)
	if recorded != 0 || len(m.all()) != 0 {
		t.Fatalf("refused requests left %d rows and %d mails behind", recorded, len(m.all()))
	}
}

func TestPerIPBudgetTurnsAFloodAwayBeforeTheDatabase(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	s := app.NewService(postgres.NewRepo(pool), &fakeMailer{}, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	for i := 0; i < 5; i++ { // the burst
		if err := s.RequestLink(ctx, fmt.Sprintf("v%d@x.pl", i), domain.ScopeViewer, "6.6.6.6", app.Locale{}); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if err := s.RequestLink(ctx, "v9@x.pl", domain.ScopeViewer, "6.6.6.6", app.Locale{}); !errors.Is(err, app.ErrUnavailable) {
		t.Fatalf("over the per-IP budget: %v, want ErrUnavailable", err)
	}
	if err := s.RequestLink(ctx, "v9@x.pl", domain.ScopeAdmin, "6.6.6.6", app.Locale{}); err != nil {
		t.Fatalf("the admin scope has its own budget: %v", err)
	}
	if err := s.RequestLink(ctx, "v9@x.pl", domain.ScopeViewer, "7.7.7.7", app.Locale{}); err != nil {
		t.Fatalf("another IP has its own budget: %v", err)
	}
	s.Wait()
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM link_requests WHERE ip = '6.6.6.6'`).Scan(&n)
	if n != 6 { // 5 viewer + 1 admin; the refused one never reached the database
		t.Fatalf("recorded %d requests from the flooding IP, want 6", n)
	}
}

func TestAdminCooldownHoldsUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", GateWait: 10 * time.Second, MaxLimitChecksAdmin: 4, PerIPBurst: -1, PerIPBurstAdmin: -1,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _, _ = s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	// Queue the burst behind a held lock, then let it go at once.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := postgres.HoldEmailLock(ctx, holder, "boss@x.pl"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ { // 10 IPs x 5 requests
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, fmt.Sprintf("6.6.6.%d", i%10), app.Locale{}); err != nil {
				t.Errorf("request %d: %v", i, err)
			}
		}()
	}
	waitForLockWaiters(t, pool, 4)
	_ = holder.Rollback(ctx)
	wg.Wait()
	s.Wait()
	if n := len(m.all()); n != 1 {
		t.Fatalf("%d mails reached the admin from a concurrent burst, want 1", n)
	}
}

func TestARequestBeingCheckedHoldsNoMailSlot(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, MaxInFlight: 1,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := postgres.HoldEmailLock(ctx, holder, "slow@x.pl"); err != nil {
		t.Fatal(err)
	}
	slow := make(chan error, 1)
	go func() { slow <- s.RequestLink(ctx, "slow@x.pl", domain.ScopeViewer, "1.1.1.1", app.Locale{}) }()
	waitForLockWaiters(t, pool, 1) // its limit check is stuck on the lock
	if err := s.RequestLink(ctx, "other@x.pl", domain.ScopeViewer, "2.2.2.2", app.Locale{}); err != nil {
		t.Fatalf("the only mail slot was taken by a request still being checked: %v", err)
	}
	_ = holder.Rollback(ctx)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if n := len(m.all()); n != 2 {
		t.Fatalf("%d mails, want 2", n)
	}
}

func TestAdminBudgetPerIPIsStrict(t *testing.T) {
	ctx := context.Background()
	s, _, c := newSvc(t, nil)
	for i := 0; i < 3; i++ { // the admin burst
		if err := s.RequestLink(ctx, fmt.Sprintf("a%d@x.pl", i), domain.ScopeAdmin, "6.6.6.6", app.Locale{}); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if err := s.RequestLink(ctx, "a9@x.pl", domain.ScopeAdmin, "6.6.6.6", app.Locale{}); !errors.Is(err, app.ErrUnavailable) {
		t.Fatalf("4th admin request from one IP: %v, want ErrUnavailable", err)
	}
	c.now = c.now.Add(30 * time.Second)
	if err := s.RequestLink(ctx, "a9@x.pl", domain.ScopeAdmin, "6.6.6.6", app.Locale{}); !errors.Is(err, app.ErrUnavailable) {
		t.Fatalf("after 30 s: %v, want still refused (1 per minute)", err)
	}
	c.now = c.now.Add(31 * time.Second)
	if err := s.RequestLink(ctx, "a9@x.pl", domain.ScopeAdmin, "6.6.6.6", app.Locale{}); err != nil {
		t.Fatalf("after a minute one more is allowed: %v", err)
	}
	s.Wait()
}

func TestViewerBudgetSwitchLeavesTheAdminBudget(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newSvc(t, func(o *app.Options) { o.PerIPBurst, o.ViewerAccounts = -1, true })
	for i := 0; i < 8; i++ { // no viewer budget: past the usual burst of 5
		if err := s.RequestLink(ctx, fmt.Sprintf("v%d@x.pl", i), domain.ScopeViewer, "6.6.6.6", app.Locale{}); err != nil {
			t.Fatalf("viewer request %d: %v", i, err)
		}
	}
	for i := 0; i < 3; i++ {
		_ = s.RequestLink(ctx, fmt.Sprintf("a%d@x.pl", i), domain.ScopeAdmin, "6.6.6.6", app.Locale{})
	}
	if err := s.RequestLink(ctx, "a9@x.pl", domain.ScopeAdmin, "6.6.6.6", app.Locale{}); !errors.Is(err, app.ErrUnavailable) {
		t.Fatalf("turning the viewer budget off must not turn off the admin one: %v", err)
	}
	s.Wait()
}

func TestFailedSendDoesNotHoldTheCooldown(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	m.err = errors.New("smtp down")
	if err := s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "1.1.1.1", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	m.mu.Lock()
	m.err = nil
	m.mu.Unlock()
	if err := s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "1.1.1.1", app.Locale{}); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if n := len(m.all()); n != 2 {
		t.Fatalf("%d send attempts, want 2: a mail that never left must not start the cooldown", n)
	}
	if _, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeAdmin); err != nil {
		t.Fatalf("a link whose send failed may still have arrived (timeout after DATA) and must work: %v", err)
	}
	if _, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[1].link), domain.ScopeAdmin); err != nil {
		t.Fatalf("the delivered link must work: %v", err)
	}
}

func TestSignInSurvivesLastLoginFailure(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_ = s.RequestLink(ctx, "v@x.pl", domain.ScopeViewer, "ip", app.Locale{})
	s.Wait()
	if _, err := pool.Exec(ctx, `ALTER TABLE users ADD CONSTRAINT no_login_stamp CHECK (last_login_at IS NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeViewer); err != nil {
		t.Fatalf("a failed last-login stamp must not fail the sign-in: %v", err)
	}
}

func TestManyIPsCannotLockOutOrFloodAdmin(t *testing.T) {
	ctx := context.Background()
	s, m, _ := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	for i := 0; i < 10; i++ { // 10 attacker addresses x 5 requests
		ip := "6.6.6." + string(rune('0'+i))
		for j := 0; j < 5; j++ {
			_ = s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, ip, app.Locale{})
		}
	}
	s.Wait()
	if n := len(m.all()); n != 1 {
		t.Fatalf("%d mails reached the admin, want 1", n)
	}
	if _, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeAdmin); err != nil {
		t.Fatalf("admin cannot sign in while strangers hammer the address: %v", err)
	}
}

func TestViewerEmailCapStillStopsMailBombing(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	for i := 0; i < 60; i++ { // different addresses, so neither the pair nor the IP cap bites first
		_ = s.RequestLink(ctx, "victim@x.pl", domain.ScopeViewer, "9.9.9."+string(rune('A'+i%26))+string(rune('a'+i/26)), app.Locale{})
	}
	s.Wait()
	if n := len(m.all()); n != 20 {
		t.Fatalf("victim received %d mails, want the per-address cap 20", n)
	}
}

func TestParallelRequestsCannotOverrunTheLimit(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", PerIPBurst: -1, PerIPBurstAdmin: -1, ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.RequestLink(ctx, "v@x.pl", domain.ScopeViewer, "1.1.1.1", app.Locale{})
		}()
	}
	wg.Wait()
	s.Wait()
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM link_requests`).Scan(&n)
	if n != 5 || len(m.all()) != 5 {
		t.Fatalf("recorded %d, mailed %d; the pair limit is 5 and must hold under concurrency", n, len(m.all()))
	}
}

func TestDisabledShellUserIsNotPromotedAndLinkStaysUnspent(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _ = s.EnsureShellUser(ctx, "g@x.pl")
	_ = s.RequestLink(ctx, "g@x.pl", domain.ScopeViewer, "ip", app.Locale{})
	s.Wait()
	_, _ = pool.Exec(ctx, `UPDATE users SET disabled = true WHERE email = 'g@x.pl'`) // disabled after the link was issued
	if _, _, err := s.ConsumeLink(ctx, tokenOf(t, m.all()[0].link), domain.ScopeViewer); !errors.Is(err, domain.ErrInvalidLink) {
		t.Fatalf("err = %v", err)
	}
	var kind string
	var sessions int
	_ = pool.QueryRow(ctx, `SELECT kind FROM users WHERE email = 'g@x.pl'`).Scan(&kind)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM sessions`).Scan(&sessions)
	if kind != "shell" || sessions != 0 {
		t.Fatalf("disabled user was changed: kind=%s sessions=%d", kind, sessions)
	}
}

func TestFailureMidSignInRollsEverythingBack(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", ViewerAccounts: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_, _ = s.EnsureShellUser(ctx, "g@x.pl")
	_ = s.RequestLink(ctx, "g@x.pl", domain.ScopeViewer, "ip", app.Locale{})
	s.Wait()
	tok := tokenOf(t, m.all()[0].link)
	if _, err := pool.Exec(ctx, `ALTER TABLE sessions ADD CONSTRAINT boom CHECK (false)`); err != nil { // the last step fails
		t.Fatal(err)
	}
	if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeViewer); err == nil {
		t.Fatal("expected the session insert to fail")
	}
	var kind string
	var used bool
	_ = pool.QueryRow(ctx, `SELECT kind FROM users WHERE email = 'g@x.pl'`).Scan(&kind)
	_ = pool.QueryRow(ctx, `SELECT used_at IS NOT NULL FROM login_links`).Scan(&used)
	if kind != "shell" || used {
		t.Fatalf("partial sign-in survived: kind=%s link spent=%v", kind, used)
	}
	_, _ = pool.Exec(ctx, `ALTER TABLE sessions DROP CONSTRAINT boom`)
	if _, _, err := s.ConsumeLink(ctx, tok, domain.ScopeViewer); err != nil {
		t.Fatalf("the link must still work once the database recovers: %v", err)
	}
}

func TestPurgeRemovesOnlyOldRows(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	s := app.NewService(postgres.NewRepo(pool), &fakeMailer{}, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	u, _, _ := s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	old, fresh := time.Now().Add(-72*time.Hour), time.Now()
	// links: expired long ago (go), used long ago but not expired (go), fresh unused (stay), used just now (stay)
	exec(`INSERT INTO login_links (id, email, token_hash, scope, expires_at, created_at, used_at) VALUES
	  (gen_random_uuid(),'a@x.pl','\x01','admin',$1,$1,NULL),
	  (gen_random_uuid(),'a@x.pl','\x05','admin',$3,$1,$1),
	  (gen_random_uuid(),'a@x.pl','\x02','admin',$3,$2,NULL),
	  (gen_random_uuid(),'a@x.pl','\x06','admin',$3,$2,$2)`, old, fresh, fresh.Add(time.Hour))
	exec(`INSERT INTO sessions (token_hash, user_id, scope, created_at, expires_at, last_seen_at) VALUES ('\x03',$1,'admin',$2,$2,$2), ('\x04',$1,'admin',$3,$4,$3)`, u.ID, old, fresh, fresh.Add(time.Hour))
	exec(`INSERT INTO link_requests (email, ip, created_at) VALUES ('a@x.pl','1',$1), ('a@x.pl','2',$2)`, old, fresh)
	l, se, r, err := s.Purge(ctx)
	if err != nil || l != 2 || se != 1 || r != 1 {
		t.Fatalf("purged links=%d sessions=%d requests=%d err=%v, want 2/1/1", l, se, r, err)
	}
	var left int
	_ = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM login_links) * 100 + (SELECT count(*) FROM sessions) * 10 + (SELECT count(*) FROM link_requests)`).Scan(&left)
	if left != 2*100+1*10+1 {
		t.Fatalf("left over: %d", left)
	}
}

func TestPurgeWorksThroughABacklogInBatches(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	s := app.NewService(postgres.NewRepo(pool), &fakeMailer{}, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if _, err := pool.Exec(ctx, `INSERT INTO link_requests (email, ip, created_at) SELECT 'a@x.pl', g::text, now() - interval '3 days' FROM generate_series(1, 2500) g`); err != nil {
		t.Fatal(err)
	}
	if _, _, r, err := s.Purge(ctx); err != nil || r != 2500 {
		t.Fatalf("purged %d requests (err %v), want all 2500 over several batches", r, err)
	}
}

// busyRepo is a Repository whose transactions always hit a lock timeout or deadlock. Only
// InTx is implemented: ConsumeLink reaches nothing else first (any other call panics on
// the nil embedded Repository).
type busyRepo struct{ app.Repository }

func (busyRepo) InTx(context.Context, func(app.Repository) error) error { return app.ErrBusy }

func TestConsumeLinkTurnsBusyIntoUnavailable(t *testing.T) {
	s := app.NewService(busyRepo{}, &fakeMailer{}, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if _, _, err := s.ConsumeLink(context.Background(), "token", domain.ScopeAdmin); !errors.Is(err, app.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable (503, retry), not a raw ErrBusy (500)", err)
	}
}
