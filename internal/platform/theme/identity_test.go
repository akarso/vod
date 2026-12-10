package theme_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
)

func TestRenderEmail_PLandEN(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	vm := theme.EmailVM{SiteName: "VOD", Link: "https://vod.example.pl/account/login/verify?token=abc&x=1", ExpiresMinutes: 15}
	for loc, want := range map[string]string{"pl": "Twój link do logowania", "en": "Your sign-in link"} {
		vm.Locale = loc
		subj, text, html, err := e.RenderEmail("login_link", loc, vm)
		if err != nil {
			t.Fatal(err)
		}
		if subj != want {
			t.Errorf("%s subject = %q", loc, subj)
		}
		if !strings.Contains(text, "token=abc&x=1") {
			t.Errorf("%s text must carry the raw link:\n%s", loc, text)
		}
		if !strings.Contains(html, `href="https://vod.example.pl/account/login/verify?token=abc&amp;x=1"`) {
			t.Errorf("%s html link must be attribute-escaped:\n%s", loc, html)
		}
	}
	if _, _, _, err := e.RenderEmail("nope", "pl", vm); err == nil {
		t.Error("unknown e-mail must fail")
	}
	if _, _, _, err := e.RenderEmail("login_link", "de", vm); err == nil {
		t.Error("unsupported locale must fail")
	}
}

func TestHeaderAccountLinkOnlyWhenEnabled(t *testing.T) {
	for _, on := range []bool{false, true} {
		e := engineFor(t, defaulttheme.FS).WithAccounts(on)
		var buf bytes.Buffer
		if err := e.Render(&buf, "home", "pl", e.HomeVM("pl", "VOD")); err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(buf.String(), `href="/account"`); has != on {
			t.Errorf("accounts=%v: account link present=%v", on, has)
		}
	}
}

func TestLoginPageModes(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	b, _ := e.Base("en", "VOD", theme.PageMeta{Title: "Sign in", Route: "login"})
	cases := map[string]struct {
		vm   theme.LoginVM
		want []string
	}{
		"form":    {theme.LoginVM{Base: b, Mode: "form", Action: "/en/account/login", Email: `"><x`, Error: "bad"}, []string{`action="/en/account/login"`, `type="email"`, `role="alert"`, `value="&#34;&gt;&lt;x"`}},
		"sent":    {theme.LoginVM{Base: b, Mode: "sent"}, []string{`role="status"`}},
		"confirm": {theme.LoginVM{Base: b, Mode: "confirm", Action: "/account/login/verify", Token: "t0k"}, []string{`name="token" value="t0k"`, `method="post"`}},
	}
	for name, c := range cases {
		var buf bytes.Buffer
		if err := e.Render(&buf, "login", "en", c.vm); err != nil {
			t.Fatal(name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(buf.String(), w) {
				t.Errorf("%s: missing %q\n%s", name, w, buf.String())
			}
		}
	}
}

func TestPath_AccountRoutes(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	for _, c := range [][3]string{{"pl", "login", "/account/login"}, {"en", "login", "/en/account/login"}, {"en", "account", "/en/account"}} {
		if got, err := e.Path(c[0], c[1]); err != nil || got != c[2] {
			t.Errorf("%v -> %q %v", c, got, err)
		}
	}
}
