package i18n_test

import (
	iofs "io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/akarso/vod/internal/platform/i18n"
)

func layer(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}

func TestT_FallbackChain(t *testing.T) {
	b, err := i18n.Load("pl", []iofs.FS{layer(map[string]string{
		"locales/pl.yaml": "a: A-pl\nonly_pl: P\n",
		"locales/en.yaml": "a: A-en\n",
	})})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ loc, key, want string }{
		{"en", "a", "A-en"},
		{"en", "only_pl", "P"},               // missing in en -> default locale
		{"de", "a", "A-pl"},                  // unknown locale -> default locale
		{"en", "missing.key", "missing.key"}, // missing everywhere -> key itself
	}
	for _, c := range cases {
		if got := b.T(c.loc, c.key); got != c.want {
			t.Errorf("T(%q,%q) = %q, want %q", c.loc, c.key, got, c.want)
		}
	}
}

func TestLoad_LaterLayerOverridesAndExtends(t *testing.T) {
	base := layer(map[string]string{"locales/pl.yaml": "a: base\nb: base\n"})
	top := layer(map[string]string{"locales/pl.yaml": "a: top\nc: top\n"})
	b, err := i18n.Load("pl", []iofs.FS{base, top})
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"a": "top", "b": "base", "c": "top"} {
		if got := b.T("pl", k); got != want {
			t.Errorf("T(pl,%s) = %q, want %q", k, got, want)
		}
	}
}

func TestLoad_NestedKeysFlattened(t *testing.T) {
	b, err := i18n.Load("pl", []iofs.FS{layer(map[string]string{"locales/pl.yaml": "home:\n  title: Tytuł\n"})})
	if err != nil {
		t.Fatal(err)
	}
	if got := b.T("pl", "home.title"); got != "Tytuł" {
		t.Fatalf("got %q", got)
	}
}

func TestLoad_BadYAMLNamesFile(t *testing.T) {
	_, err := i18n.Load("pl", []iofs.FS{layer(map[string]string{"locales/pl.yaml": "a: [unclosed"})})
	if err == nil || !strings.Contains(err.Error(), "locales/pl.yaml") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoad_LayerWithoutLocalesDirIsFine(t *testing.T) {
	if _, err := i18n.Load("pl", []iofs.FS{layer(map[string]string{"x": "y"})}); err != nil {
		t.Fatal(err)
	}
}

func TestBundle_DefaultLocale(t *testing.T) {
	b, _ := i18n.Load("en", nil)
	if b.Default() != "en" {
		t.Fatalf("Default() = %q", b.Default())
	}
}
