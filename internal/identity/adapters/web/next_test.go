package web_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

const nextField = `name="next" value="/catalog/wesele/watch"`

func TestViewerLogin_NextField(t *testing.T) {
	e := setup(t, true)
	if body := e.do("GET", "/account/login?next=/catalog/wesele/watch", nil).Body.String(); !strings.Contains(body, nextField) {
		t.Fatal("good next: no hidden field")
	}
	for _, bad := range []string{"//evil.example", "/admin/", "/catalog/wesele", "https://evil.example/catalog/x/watch"} {
		if body := e.do("GET", "/account/login?next="+url.QueryEscape(bad), nil).Body.String(); strings.Contains(body, `name="next"`) {
			t.Errorf("bad next %q kept", bad)
		}
	}
	rec := e.do("POST", "/account/login", url.Values{"email": {"not an email"}, "next": {"/catalog/wesele/watch"}})
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), nextField) {
		t.Fatalf("bad e-mail: %d, next not kept", rec.Code)
	}
}

func (e env) signIn(t *testing.T, email, next string) (int, string) {
	t.Helper()
	n := e.mail.count()
	if rec := e.do("POST", "/account/login", url.Values{"email": {email}, "next": {next}}); rec.Code != 200 {
		t.Fatalf("login request: %d", rec.Code)
	}
	e.svc.Wait()
	if e.mail.count() != n+1 {
		t.Fatal("no mail")
	}
	return e.verify(t)
}

func (e env) verify(t *testing.T) (int, string) {
	t.Helper()
	rec := e.do("POST", "/account/login/verify", url.Values{"token": {tokenIn(t, e.mail.last(t))}})
	return rec.Code, rec.Header().Get("Location")
}

func TestViewerLogin_ReturnsToPlayer(t *testing.T) {
	e := setup(t, true)
	// next posted without the GET: stored only if it is a player page
	if code, loc := e.signIn(t, "a@x.pl", "/en/catalog/wesele/watch"); code != 303 || loc != "/en/catalog/wesele/watch" {
		t.Fatalf("good next: %d %q", code, loc)
	}
	if code, loc := e.signIn(t, "b@x.pl", "//evil.example"); code != 303 || loc != "/account" {
		t.Fatalf("bad next: %d %q", code, loc)
	}
	// a next forged in the database is checked again before the redirect
	if rec := e.do("POST", "/account/login", url.Values{"email": {"c@x.pl"}, "next": {"/catalog/wesele/watch"}}); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	e.svc.Wait()
	if _, err := e.pool.Exec(context.Background(), `UPDATE login_links SET next = '//evil.example' WHERE email = 'c@x.pl'`); err != nil {
		t.Fatal(err)
	}
	if code, loc := e.verify(t); code != 303 || loc != "/account" {
		t.Fatalf("forged next: %d %q", code, loc)
	}
}

func (m *mailbox) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.links)
}
