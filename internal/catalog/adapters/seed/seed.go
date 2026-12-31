// Package seed reads the YAML catalog seed used until the admin panel exists.
package seed

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/akarso/vod/internal/catalog/domain"
)

type Translation struct {
	Name     string `yaml:"name"`
	Synopsis string `yaml:"synopsis"`
}

type Contributor struct {
	Slug string `yaml:"slug"`
	Name string `yaml:"name"`
}

type Collection struct {
	Slug     string            `yaml:"slug"`
	Position int               `yaml:"position"`
	Names    map[string]string `yaml:"names"`
}

type Credit struct {
	Contributor string `yaml:"contributor"`
	Role        string `yaml:"role"`
}

type Title struct {
	Slug           string                 `yaml:"slug"`
	Kind           string                 `yaml:"kind"`
	Year           int                    `yaml:"year"`
	DurationMin    int                    `yaml:"duration_min"`
	Published      bool                   `yaml:"published"`
	FreeForViewers bool                   `yaml:"free_for_viewers"`
	Translations   map[string]Translation `yaml:"translations"`
	Images         []string               `yaml:"images"`
	Credits        []Credit               `yaml:"credits"`
	Collections    []string               `yaml:"collections"`
}

// Doc is a whole seed file.
type Doc struct {
	Contributors []Contributor `yaml:"contributors"`
	Collections  []Collection  `yaml:"collections"`
	Titles       []Title       `yaml:"titles"`
}

// Options say what a valid document is for this installation.
type Options struct {
	DefaultLocale string
	Locales       []string // locales of the active theme
	MediaDir      string   // image files must exist below it; required when any title has images
}

// Parse reads and validates a seed document. It rejects unknown keys.
func Parse(r io.Reader, o Options) (Doc, error) {
	var d Doc
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil && !errors.Is(err, io.EOF) {
		return Doc{}, fmt.Errorf("seed: parse: %w", err)
	}
	if err := d.validate(o); err != nil {
		return Doc{}, err
	}
	return d, nil
}

func (d Doc) validate(o Options) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("seed: "+format, a...)) }
	checkLocale := func(where, loc string) {
		if !slices.Contains(o.Locales, loc) {
			bad("%s: locale %q is not in the theme locales %v", where, loc, o.Locales)
		}
	}
	contributors := map[string]bool{}
	for _, c := range d.Contributors {
		if !domain.ValidSlug(c.Slug) {
			bad("contributor slug %q is invalid", c.Slug)
		}
		if c.Name == "" {
			bad("contributor %q: empty name", c.Slug)
		}
		if contributors[c.Slug] {
			bad("duplicate contributor %q", c.Slug)
		}
		contributors[c.Slug] = true
	}
	collections := map[string]bool{}
	for _, c := range d.Collections {
		if !domain.ValidSlug(c.Slug) {
			bad("collection slug %q is invalid", c.Slug)
		}
		if collections[c.Slug] {
			bad("duplicate collection %q", c.Slug)
		}
		collections[c.Slug] = true
		if c.Names[o.DefaultLocale] == "" {
			bad("collection %q: missing name in default locale %q", c.Slug, o.DefaultLocale)
		}
		for loc, n := range c.Names {
			checkLocale("collection "+c.Slug, loc)
			if n == "" {
				bad("collection %q: empty name for %q", c.Slug, loc)
			}
		}
	}
	var root *os.Root
	titles := map[string]bool{}
	for _, t := range d.Titles {
		if !domain.ValidSlug(t.Slug) {
			bad("title slug %q is invalid", t.Slug)
		}
		if titles[t.Slug] {
			bad("duplicate title %q", t.Slug)
		}
		titles[t.Slug] = true
		if t.Translations[o.DefaultLocale].Name == "" {
			bad("title %q: missing name in default locale %q", t.Slug, o.DefaultLocale)
		}
		for loc, tr := range t.Translations {
			checkLocale("title "+t.Slug, loc)
			if tr.Name == "" {
				bad("title %q: empty name for %q", t.Slug, loc)
			}
		}
		if t.Year < 0 || t.Year > 9999 {
			bad("title %q: year %d out of range 0..9999", t.Slug, t.Year)
		}
		if t.DurationMin < 0 || t.DurationMin > 100000 {
			bad("title %q: duration_min %d out of range 0..100000", t.Slug, t.DurationMin)
		}
		seenCredit := map[Credit]bool{}
		for _, c := range t.Credits {
			if seenCredit[c] {
				bad("title %q: duplicate credit %s/%s", t.Slug, c.Contributor, c.Role)
			}
			seenCredit[c] = true
			if !contributors[c.Contributor] {
				bad("title %q: unknown contributor %q", t.Slug, c.Contributor)
			}
			if c.Role == "" {
				bad("title %q: credit of %q has no role", t.Slug, c.Contributor)
			}
		}
		seenCol := map[string]bool{}
		for _, c := range t.Collections {
			if seenCol[c] {
				bad("title %q: collection %q listed twice", t.Slug, c)
			}
			seenCol[c] = true
			if !collections[c] {
				bad("title %q: unknown collection %q", t.Slug, c)
			}
		}
		for _, img := range t.Images {
			if !fs.ValidPath(img) || img == "." {
				bad("title %q: invalid image path %q", t.Slug, img)
				continue
			}
			if strings.HasPrefix(img, "titles/") {
				bad("title %q: image %q is under titles/, which is reserved for images uploaded in the admin panel", t.Slug, img)
				continue
			}
			if !domain.ImageExt(img) {
				bad("title %q: image %q is not a servable image type (jpg, jpeg, png, webp, gif, avif)", t.Slug, img)
				continue
			}
			if o.MediaDir == "" {
				bad("title %q: images need media_dir (VOD_MEDIA_DIR)", t.Slug)
				continue
			}
			if root == nil {
				r, err := os.OpenRoot(o.MediaDir)
				if err != nil {
					bad("media_dir: %v", err)
					continue
				}
				defer func() { _ = r.Close() }()
				root = r
			}
			// Symlinks are refused outright: nginx serves media with disable_symlinks on,
			// so a symlinked file that imports fine would be a 403 in production.
			if err := noSymlinks(root, img); err != nil {
				bad("title %q: image %q: %v", t.Slug, img, err)
			}
		}
	}
	return errors.Join(errs...)
}

// noSymlinks checks that name exists below root and that no path component is a symlink.
func noSymlinks(root *os.Root, name string) error {
	parts := strings.Split(name, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		st, err := root.Lstat(p)
		if err != nil {
			return err
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink (not allowed)", p)
		}
		if i == len(parts)-1 && !st.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
	}
	return nil
}
