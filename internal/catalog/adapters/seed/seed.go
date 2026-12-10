// Package seed reads the YAML catalog seed used until the admin panel exists.
package seed

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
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
	Slug         string                 `yaml:"slug"`
	Kind         string                 `yaml:"kind"`
	Year         int                    `yaml:"year"`
	DurationMin  int                    `yaml:"duration_min"`
	Published    bool                   `yaml:"published"`
	Translations map[string]Translation `yaml:"translations"`
	Images       []string               `yaml:"images"`
	Credits      []Credit               `yaml:"credits"`
	Collections  []string               `yaml:"collections"`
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

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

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
		if !slugRe.MatchString(c.Slug) {
			bad("contributor slug %q is invalid", c.Slug)
		}
		if c.Name == "" {
			bad("contributor %q: empty name", c.Slug)
		}
		contributors[c.Slug] = true
	}
	collections := map[string]bool{}
	for _, c := range d.Collections {
		if !slugRe.MatchString(c.Slug) {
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
		if !slugRe.MatchString(t.Slug) {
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
		for _, c := range t.Credits {
			if !contributors[c.Contributor] {
				bad("title %q: unknown contributor %q", t.Slug, c.Contributor)
			}
			if c.Role == "" {
				bad("title %q: credit of %q has no role", t.Slug, c.Contributor)
			}
		}
		for _, c := range t.Collections {
			if !collections[c] {
				bad("title %q: unknown collection %q", t.Slug, c)
			}
		}
		for _, img := range t.Images {
			if !fs.ValidPath(img) || img == "." {
				bad("title %q: invalid image path %q", t.Slug, img)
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
			// Root refuses to follow a symlink out of media_dir.
			if _, err := root.Stat(img); err != nil {
				bad("title %q: image %q: %v", t.Slug, img, err)
			}
		}
	}
	return errors.Join(errs...)
}
