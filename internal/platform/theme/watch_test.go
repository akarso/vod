package theme_test

import (
	"bytes"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
)

func TestPath_Watch(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	for loc, want := range map[string]string{"pl": "/catalog/wesele/watch", "en": "/en/catalog/wesele/watch"} {
		if got, err := e.Path(loc, "watch", "wesele"); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", loc, got, err, want)
		}
	}
	if _, err := e.Path("pl", "watch"); err == nil {
		t.Error("watch without a slug")
	}
}

// next after sign-in may only be a player page of this site.
func TestMatchWatch(t *testing.T) {
	e := engineFor(t, defaulttheme.FS) // default locale pl, also en
	for raw, want := range map[string][2]string{
		"/catalog/wesele/watch":    {"pl", "wesele"},
		"/en/catalog/wesele/watch": {"en", "wesele"},
		"/catalog/a-1/watch":       {"pl", "a-1"},
	} {
		if loc, slug, ok := e.MatchWatch(raw); !ok || loc != want[0] || slug != want[1] {
			t.Errorf("%q: %q %q %v, want %v", raw, loc, slug, ok, want)
		}
	}
	for _, raw := range []string{
		"", "/", "/pl/catalog/wesele/watch", "//evil.example", "/%09/evil.example", "/\t/evil.example",
		"/catalog/x/watch\r\n", "https://evil.example/catalog/x/watch", "/\\evil", "/catalog/x\\/watch",
		"/admin/titles", "/catalog/wesele", "/catalog/Bad_Slug/watch", "/catalog/wesele/watch?x=1",
		"/catalog/wesele/watch?", "/catalog/wesele/watch#x", "/catalog/wesele/watch/", "/catalog//watch",
		"/catalog/we%73ele/watch", "/de/catalog/wesele/watch", "/catalog/wesele/watch\x7f", "catalog/wesele/watch",
		"/catalog/" + strings.Repeat("a", 513-len("/catalog//watch")) + "/watch",
	} {
		if loc, slug, ok := e.MatchWatch(raw); ok {
			t.Errorf("%q accepted as %q %q", raw, loc, slug)
		}
	}
	long := "/catalog/" + strings.Repeat("a", 512-len("/catalog//watch")) + "/watch"
	if _, _, ok := e.MatchWatch(long); !ok {
		t.Errorf("512 characters refused")
	}
}

// Both shipped themes send next back from the sign-in form.
func TestLoginNextField(t *testing.T) {
	for name, fsys := range map[string]fs.FS{
		"default": defaulttheme.FS,
		"polonia": theme.Overlay(os.DirFS("../../../themes/polonia"), defaulttheme.FS),
	} {
		e := engineFor(t, fsys)
		b, _ := e.Base("pl", "VOD", theme.PageMeta{Title: "x", Route: "login"})
		for next, want := range map[string]bool{"/catalog/wesele/watch": true, "": false} {
			var buf bytes.Buffer
			if err := e.Render(&buf, "login", "pl", theme.LoginVM{Base: b, Mode: "form", Action: "/account/login", Next: next}); err != nil {
				t.Fatal(name, err)
			}
			if got := strings.Contains(buf.String(), `<input type="hidden" name="next" value="/catalog/wesele/watch">`); got != want {
				t.Errorf("%s, next %q: field %v", name, next, got)
			}
			if !want && strings.Contains(buf.String(), `name="next"`) {
				t.Errorf("%s: empty next rendered", name)
			}
		}
	}
}
