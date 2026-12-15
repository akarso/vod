package theme_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
)

func TestPath_Routes(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	cases := []struct {
		loc, route string
		args       []string
		want       string
	}{
		{"pl", "home", nil, "/"},
		{"en", "home", nil, "/en/"},
		{"pl", "catalog", nil, "/catalog/"},
		{"en", "catalog", nil, "/en/catalog/"},
		{"pl", "title", []string{"wesele"}, "/catalog/wesele"},
		{"en", "collection", []string{"dramat"}, "/en/collections/dramat"},
		{"pl", "title", []string{"a b/c"}, "/catalog/a%20b%2Fc"},
	}
	for _, c := range cases {
		got, err := e.Path(c.loc, c.route, c.args...)
		if err != nil || got != c.want {
			t.Errorf("Path(%s,%s,%v) = %q, %v; want %q", c.loc, c.route, c.args, got, err, c.want)
		}
	}
	for _, bad := range [][]string{{"title"}, {"nope", "x"}} {
		if _, err := e.Path("pl", bad[0], bad[1:]...); err == nil {
			t.Errorf("Path(%v) must fail", bad)
		}
	}
}

func TestMedia_EscapesPath(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	if got := e.Media("posters/a b.jpg"); got != "/media/posters/a%20b.jpg" {
		t.Fatalf("got %q", got)
	}
}

func TestFixturesRenderWithSEO(t *testing.T) {
	e := engineFor(t, defaulttheme.FS).WithBaseURL("https://vod.example.pl")
	vm, err := e.Fixture("title", "en")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := e.Render(&buf, "title", "en", vm); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		`<link rel="canonical" href="https://vod.example.pl/en/catalog/sample">`,
		`<link rel="alternate" hreflang="pl" href="https://vod.example.pl/catalog/sample">`,
		`<link rel="alternate" hreflang="en" href="https://vod.example.pl/en/catalog/sample">`,
		`<link rel="alternate" hreflang="x-default" href="https://vod.example.pl/catalog/sample">`,
		`<meta name="description" content="Three siblings return to a house that must be sold by the end of summer.`,
		`<meta property="og:type" content="video.movie">`,
		`<h1>The Garden at Dusk</h1>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}

func TestTitlePage_EscapesHTML(t *testing.T) {
	e := engineFor(t, defaulttheme.FS)
	b, err := e.Base("pl", "VOD", theme.PageMeta{Title: "T", Route: "title", Args: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	b.Description = `"><script>alert(1)</script>`
	vm := theme.TitleVM{Base: b, Name: "<i>x</i>", Synopsis: "<script>alert(2)</script>"}
	var buf bytes.Buffer
	if err := e.Render(&buf, "title", "pl", vm); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "<script>alert") {
		t.Fatalf("unescaped HTML in output:\n%s", buf.String())
	}
}

func TestNotFoundHasNoCanonical(t *testing.T) {
	e := engineFor(t, defaulttheme.FS).WithBaseURL("https://x.pl")
	var buf bytes.Buffer
	if err := e.Render(&buf, "notfound", "pl", e.NotFoundVM("pl", "VOD")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), `rel="canonical"`) {
		t.Fatal("404 page must not have a canonical link")
	}
}
