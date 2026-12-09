package theme_test

import (
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/akarso/vod/internal/platform/theme"
)

func files(m map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for k, v := range m {
		out[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return out
}

func TestOverlay_FallsBackToBase(t *testing.T) {
	o := theme.Overlay(files(nil), files(map[string]string{"a.txt": "base"}))
	b, err := fs.ReadFile(o, "a.txt")
	if err != nil || string(b) != "base" {
		t.Fatalf("b=%q err=%v", b, err)
	}
}

func TestOverlay_PrefersTop(t *testing.T) {
	o := theme.Overlay(files(map[string]string{"a.txt": "top"}), files(map[string]string{"a.txt": "base"}))
	b, _ := fs.ReadFile(o, "a.txt")
	if string(b) != "top" {
		t.Fatalf("b=%q", b)
	}
}

func TestOverlay_MissingEverywhereIsNotExist(t *testing.T) {
	o := theme.Overlay(files(nil), files(nil))
	if _, err := fs.ReadFile(o, "nope"); !errorsIsNotExist(err) {
		t.Fatalf("err=%v", err)
	}
}

func TestOverlay_RejectsTraversal(t *testing.T) {
	o := theme.Overlay(files(map[string]string{"a.txt": "x"}), files(nil))
	for _, p := range []string{"../a.txt", "/etc/passwd", "a/../../a.txt"} {
		if _, err := o.Open(p); err == nil {
			t.Errorf("Open(%q) succeeded, want error", p)
		}
	}
}

func TestOverlay_ReadDirMergesAndTopWins(t *testing.T) {
	o := theme.Overlay(
		files(map[string]string{"pages/home.html": "top", "pages/extra.html": "x"}),
		files(map[string]string{"pages/home.html": "base", "pages/catalog.html": "c"}),
	)
	es, err := fs.ReadDir(o, "pages")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"catalog.html", "extra.html", "home.html"}) {
		t.Fatalf("names=%v", names)
	}
}

func TestOverlay_GlobSeesBothLayers(t *testing.T) {
	o := theme.Overlay(files(map[string]string{"pages/a.html": ""}), files(map[string]string{"pages/b.html": ""}))
	m, err := fs.Glob(o, "pages/*.html")
	if err != nil || len(m) != 2 {
		t.Fatalf("m=%v err=%v", m, err)
	}
}
