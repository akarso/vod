package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
)

// A viewer link carries where to return after sign-in; an admin link never does.
func TestLinkNext(t *testing.T) {
	ctx := context.Background()
	s, m, c := newSvc(t, func(o *app.Options) { o.ViewerAccounts = true })
	if err := s.RequestLinkTo(ctx, "v@x.pl", domain.ScopeViewer, "ip", app.Locale{}, "/catalog/wesele/watch"); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	tok := tokenOf(t, m.all()[0].link)
	if _, u, next, err := s.ConsumeLinkNext(ctx, tok, domain.ScopeViewer); err != nil || next != "/catalog/wesele/watch" || u.Email != "v@x.pl" {
		t.Fatalf("consume: %q %+v %v", next, u, err)
	}
	if _, _, next, err := s.ConsumeLinkNext(ctx, tok, domain.ScopeViewer); !errors.Is(err, domain.ErrInvalidLink) || next != "" {
		t.Fatalf("used link: %q %v", next, err)
	}

	if err := s.RequestLinkTo(ctx, "w@x.pl", domain.ScopeViewer, "ip", app.Locale{}, "/catalog/lalka/watch"); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	expired := tokenOf(t, m.all()[1].link)
	c.now = c.now.Add(16 * time.Minute)
	if _, _, next, err := s.ConsumeLinkNext(ctx, expired, domain.ScopeViewer); !errors.Is(err, domain.ErrInvalidLink) || next != "" {
		t.Fatalf("expired link: %q %v", next, err)
	}

	if _, _, err := s.CreateAdmin(ctx, "a@x.pl", domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestLinkTo(ctx, "a@x.pl", domain.ScopeAdmin, "ip", app.Locale{}, "/catalog/wesele/watch"); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if _, _, next, err := s.ConsumeLinkNext(ctx, tokenOf(t, m.all()[2].link), domain.ScopeAdmin); err != nil || next != "" {
		t.Fatalf("admin link kept next %q (%v)", next, err)
	}
}
