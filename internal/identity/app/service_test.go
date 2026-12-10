package app_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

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
	s, m, c := newSvc(t, nil)
	_, _, _ = s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin)
	for i := 0; i < 8; i++ {
		if err := s.RequestLink(ctx, "a@x.pl", domain.ScopeAdmin, "9.9.9.9", app.Locale{}); err != nil {
			t.Fatal(err)
		}
	}
	s.Wait()
	if n := len(m.all()); n != 5 {
		t.Fatalf("per-email limit: %d mails, want 5", n)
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
	s, m, _ := newSvc(t, nil)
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
