package domain_test

import (
	"bytes"
	"testing"

	"github.com/akarso/vod/internal/identity/domain"
)

func TestNormalizeEmail(t *testing.T) {
	ok := map[string]string{"  Jan@Example.PL ": "jan@example.pl", "a+b@x.io": "a+b@x.io"}
	for in, want := range ok {
		if got, err := domain.NormalizeEmail(in); err != nil || got != want {
			t.Errorf("%q -> %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "x", "a@", "Jan <jan@x.pl>", "a@b.c, d@e.f", "a@b.pl\r\nBcc: x@y.z"} {
		if _, err := domain.NormalizeEmail(in); err == nil {
			t.Errorf("%q must be rejected", in)
		}
	}
}

func TestTokens(t *testing.T) {
	a, ha := domain.NewToken()
	b, hb := domain.NewToken()
	if a == b || bytes.Equal(ha, hb) || len(a) < 40 {
		t.Fatal("tokens must be unique and long")
	}
	if !bytes.Equal(domain.HashToken(a), ha) {
		t.Fatal("HashToken must reproduce the stored hash")
	}
}

func TestUserIsAdmin(t *testing.T) {
	if (domain.User{}).IsAdmin() || (domain.User{Role: domain.RoleAdmin, Disabled: true}).IsAdmin() || !(domain.User{Role: domain.RoleEditor}).IsAdmin() {
		t.Fatal("IsAdmin")
	}
	if _, err := domain.ParseRole("root"); err == nil {
		t.Fatal("unknown role must fail")
	}
}
