package admin_test

import (
	"testing"
	"testing/fstest"

	"github.com/akarso/vod/internal/platform/admin"
)

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"layouts/base.html": {Data: []byte(`{{ block "content" . }}{{ end }}`)},
		"pages/plain.html":  {Data: []byte(`{{ define "content" }}{{ .Title }}{{ end }}`)},
		"pages/titles.html": {Data: []byte(`{{ define "content" }}{{ range .Titles }}{{ .Name }}{{ end }}{{ end }}`)},
		"locales/pl.yaml":   {Data: []byte("nav:\n  dashboard: Pulpit\n  titles: Tytuły\n")},
	}
}

func newRenderer(t *testing.T) *admin.Renderer {
	t.Helper()
	r, err := admin.New(testFS(), fstest.MapFS{}, "pl")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNav_ActiveByPrefix(t *testing.T) {
	r := newRenderer(t)
	r.AddNav("nav.titles", "/admin/titles")
	cases := map[string][]bool{
		"/admin/":           {true, false},
		"/admin/titles":     {false, true},
		"/admin/titles/123": {false, true},
		"/admin/titlesx":    {false, false},
	}
	for path, want := range cases {
		nav := r.Nav(path)
		if len(nav) != 2 || nav[0].Label != "Pulpit" || nav[0].URL != "/admin/" || nav[1].Label != "Tytuły" || nav[1].URL != "/admin/titles" {
			t.Fatalf("Nav(%q) = %+v", path, nav)
		}
		if nav[0].Active != want[0] || nav[1].Active != want[1] {
			t.Errorf("Nav(%q) active = %v,%v want %v", path, nav[0].Active, nav[1].Active, want)
		}
	}
}

type titlesVM struct {
	admin.Base
	Titles []struct{ Name string }
}

func TestCheck_UsesFixtures(t *testing.T) {
	r := newRenderer(t)
	if err := r.Check(nil); err == nil {
		t.Fatal("Check without a fixture for a page needing .Titles passed")
	}
	if err := r.Check(map[string]any{"titles": titlesVM{Titles: []struct{ Name string }{{"Wesele"}}}}); err != nil {
		t.Fatalf("Check with fixture = %v", err)
	}
}
