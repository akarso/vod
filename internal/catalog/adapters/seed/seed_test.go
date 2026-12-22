package seed_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/catalog/adapters/seed"
)

const valid = `
contributors:
  - {slug: jan-kowalski, name: Jan Kowalski}
collections:
  - slug: dramat
    position: 1
    names: {pl: Dramat, en: Drama}
titles:
  - slug: wesele
    year: 2019
    duration_min: 120
    published: true
    translations:
      pl: {name: Wesele, synopsis: "<b>Opis</b>"}
      en: {name: The Wedding}
    images: [posters/wesele.jpg]
    credits:
      - {contributor: jan-kowalski, role: director}
    collections: [dramat]
`

func media(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var opts = func(dir string) seed.Options {
	return seed.Options{DefaultLocale: "pl", Locales: []string{"pl", "en"}, MediaDir: dir}
}

func TestParse_Valid(t *testing.T) {
	doc, err := seed.Parse(strings.NewReader(valid), opts(media(t, "posters/wesele.jpg")))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Titles) != 1 || doc.Titles[0].Translations["pl"].Synopsis != "<b>Opis</b>" || !doc.Titles[0].Published {
		t.Fatalf("doc = %+v", doc)
	}
}

func TestParse_Rejects(t *testing.T) {
	m := media(t, "posters/wesele.jpg")
	cases := map[string]struct {
		mut  func(string) string
		want string
	}{
		"unknown key": {func(s string) string { return s + "\nbogus: 1\n" }, "bogus"},
		"bad slug":    {func(s string) string { return strings.Replace(s, "slug: wesele", "slug: Wesele!", 1) }, "slug"},
		"missing default": {func(s string) string {
			return strings.Replace(s, "pl: {name: Wesele, synopsis: \"<b>Opis</b>\"}", "", 1)
		}, "default locale"},
		"unknown locale":     {func(s string) string { return strings.Replace(s, "en: {name: The Wedding}", "de: {name: X}", 1) }, "locale"},
		"missing image":      {func(s string) string { return strings.Replace(s, "posters/wesele.jpg]", "posters/nope.jpg]", 1) }, "nope.jpg"},
		"image escapes":      {func(s string) string { return strings.Replace(s, "posters/wesele.jpg]", "../x.jpg]", 1) }, "image"},
		"unknown credit":     {func(s string) string { return strings.Replace(s, "contributor: jan-kowalski", "contributor: ktos", 1) }, "ktos"},
		"unknown collection": {func(s string) string { return strings.Replace(s, "collections: [dramat]", "collections: [inne]", 1) }, "inne"},
		"duplicate credit": {func(s string) string {
			return strings.Replace(s, "credits:\n      - {contributor: jan-kowalski, role: director}", "credits:\n      - {contributor: jan-kowalski, role: director}\n      - {contributor: jan-kowalski, role: director}", 1)
		}, "duplicate credit"},
		"duplicate collection on title": {func(s string) string {
			return strings.Replace(s, "collections: [dramat]", "collections: [dramat, dramat]", 1)
		}, "twice"},
		"duplicate contributor": {func(s string) string {
			return strings.Replace(s, "collections:\n  - slug", "  - {slug: jan-kowalski, name: Inny}\ncollections:\n  - slug", 1)
		}, "duplicate contributor"},
		"negative year":  {func(s string) string { return strings.Replace(s, "year: 2019", "year: -1", 1) }, "year"},
		"huge duration":  {func(s string) string { return strings.Replace(s, "duration_min: 120", "duration_min: 99999999999", 1) }, "duration_min"},
		"not an image":   {func(s string) string { return strings.Replace(s, "posters/wesele.jpg]", "posters/wesele.html]", 1) }, "servable"},
		"duplicate slug": {func(s string) string { return s + "\n  - {slug: wesele, translations: {pl: {name: X}}}\n" }, "duplicate"},
	}
	for name, c := range cases {
		if _, err := seed.Parse(strings.NewReader(c.mut(valid)), opts(m)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want containing %q", name, err, c.want)
		}
	}
}

func TestParse_ImageSymlinkOutsideMediaDirRejected(t *testing.T) {
	m := media(t)
	outside := filepath.Join(t.TempDir(), "secret.jpg")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(m, "leak.jpg")); err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(valid, "posters/wesele.jpg]", "leak.jpg]", 1)
	if _, err := seed.Parse(strings.NewReader(src), opts(m)); err == nil {
		t.Fatal("symlink escaping media_dir must be rejected")
	}
}

func TestParse_ImagesNeedMediaDir(t *testing.T) {
	if _, err := seed.Parse(strings.NewReader(valid), opts("")); err == nil || !strings.Contains(err.Error(), "media_dir") {
		t.Fatalf("err = %v", err)
	}
}

func TestParse_SymlinkInsideMediaDirRejected(t *testing.T) {
	m := media(t, "real.jpg")
	if err := os.Symlink("real.jpg", filepath.Join(m, "link.jpg")); err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(valid, "posters/wesele.jpg]", "link.jpg]", 1)
	if _, err := seed.Parse(strings.NewReader(src), opts(m)); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v, want symlink error (nginx would refuse it)", err)
	}
}

func TestParse_DirectoryNamedLikeImageRejected(t *testing.T) {
	m := media(t, "dir.jpg/inner.txt")
	src := strings.Replace(valid, "posters/wesele.jpg]", "dir.jpg]", 1)
	if _, err := seed.Parse(strings.NewReader(src), opts(m)); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("err = %v", err)
	}
}

// titles/ belongs to the admin panel: the panel deletes files there, so the file
// must not point at it (an operator's photo would be deleted with a panel image).
func TestParse_RefusesPanelImagePaths(t *testing.T) {
	m := media(t, "titles/wesele/a.jpg")
	src := strings.Replace(valid, "posters/wesele.jpg]", "titles/wesele/a.jpg]", 1)
	if _, err := seed.Parse(strings.NewReader(src), opts(m)); err == nil || !strings.Contains(err.Error(), "titles/") {
		t.Fatalf("err = %v", err)
	}
}
