// Package domain holds the catalog's pure types (stdlib only).
package domain

import (
	"errors"
	"path"
	"regexp"
	"strings"
)

// ErrNotFound is returned when a title or collection does not exist or is not published.
var ErrNotFound = errors.New("catalog: not found")

// Translation is the localized text of a title.
type Translation struct {
	Name     string
	Synopsis string
}

// Credit names a contributor and their role on a title.
type Credit struct {
	Name string
	Role string
}

// Collection groups titles (category, season, cycle).
type Collection struct {
	Slug  string
	Names map[string]string
}

// Label is the collection name in locale, falling back to def, then to the slug.
func (c Collection) Label(locale, def string) string {
	if n := c.Names[locale]; n != "" {
		return n
	}
	if n := c.Names[def]; n != "" {
		return n
	}
	return c.Slug
}

// Title is a published catalog entry with all of its translations.
type Title struct {
	Slug         string
	Kind         string
	Year         int // 0 = unknown
	DurationMin  int // 0 = unknown
	Translations map[string]Translation
	Images       []string // paths relative to the media dir, first is the poster
	Credits      []Credit
	Collections  []Collection
}

// Text returns the translation for locale; when its name is empty the default
// locale's translation is returned as a whole (never a mix of two languages).
func (t Title) Text(locale, def string) Translation {
	if tr := t.Translations[locale]; tr.Name != "" {
		return tr
	}
	return t.Translations[def]
}

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidSlug reports whether s is a well-formed slug (the same rule as the database CHECK).
func ValidSlug(s string) bool { return slugRe.MatchString(s) }

var imageExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".avif": true}

// ImageExt reports whether name has the extension of a servable image type
// (keep in step with deploy/nginx/vod.conf).
func ImageExt(name string) bool { return imageExts[strings.ToLower(path.Ext(name))] }

// SitemapTitle is what the sitemap needs of a published title: no heavy data.
type SitemapTitle struct {
	Slug    string
	Locales []string // locales that have a real translation
}

// Featured picks the title for the home page hero from titles in catalog order:
// the first one with a picture, else the first one. ok is false for no titles.
func Featured(titles []Title) (t Title, ok bool) {
	for _, t := range titles {
		if len(t.Images) > 0 {
			return t, true
		}
	}
	if len(titles) == 0 {
		return Title{}, false
	}
	return titles[0], true
}
