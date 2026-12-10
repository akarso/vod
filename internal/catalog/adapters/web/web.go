// Package web is the catalog's HTTP adapter: public pages, sitemap, robots and media files.
package web

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/akarso/vod/internal/catalog/adapters/seed"
	"github.com/akarso/vod/internal/catalog/app"
	"github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/theme"
)

// Deps are what the adapter needs from the composition root.
type Deps struct {
	Svc      *app.Service
	Engine   func() (*theme.Engine, error) // per request so theme:preview can reload
	SiteName string
	MediaDir string // empty: /media/ is always 404
	NotFound http.Handler
	Log      *slog.Logger
	Debug    bool
}

type handler struct{ Deps }

// Mount registers the catalog routes for every locale of the theme.
func Mount(r chi.Router, d Deps) error {
	h := handler{d}
	e, err := d.Engine()
	if err != nil {
		return fmt.Errorf("catalog routes: %w", err)
	}
	for _, loc := range e.Locales() {
		catalog, _ := e.Path(loc, "catalog")
		r.Get(catalog, h.list(loc, false, ""))
		r.Get(strings.TrimSuffix(catalog, "/"), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, catalog, http.StatusMovedPermanently)
		})
		title, _ := e.Path(loc, "title", "{slug}")
		r.Get(strings.NewReplacer("%7Bslug%7D", "{slug}").Replace(title), h.title(loc, strings.TrimSuffix(title, "%7Bslug%7D")))
		coll, _ := e.Path(loc, "collection", "{slug}")
		r.Get(strings.NewReplacer("%7Bslug%7D", "{slug}").Replace(coll), h.list(loc, true, strings.TrimSuffix(coll, "%7Bslug%7D")))
	}
	r.Get("/sitemap.xml", h.sitemap)
	r.Get("/robots.txt", h.robots)
	r.Get("/media/*", h.media())
	return nil
}

func (h handler) fail(w http.ResponseWriter, r *http.Request, msg string, err error) {
	h.Log.Error(msg, "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
	if h.Debug {
		http.Error(w, msg+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	http.Error(w, msg, http.StatusInternalServerError)
}

// page renders a contract page; any failure is a 500 and nothing partial is sent.
func (h handler) page(w http.ResponseWriter, r *http.Request, e *theme.Engine, name, loc string, vm any) {
	var buf bytes.Buffer
	if err := e.Render(&buf, name, loc, vm); err != nil {
		h.fail(w, r, "render error", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (h handler) list(loc string, byCollection bool, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		e, err := h.Engine()
		if err != nil {
			h.fail(w, r, "theme error", err)
			return
		}
		def := e.DefaultLocale()
		slug := ""
		if byCollection {
			var ok bool
			if slug, ok = slugAfter(r, prefix); !ok {
				h.NotFound.ServeHTTP(w, r)
				return
			}
		}
		titles, active, err := h.Svc.Titles(r.Context(), slug)
		if errors.Is(err, domain.ErrNotFound) {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		if err != nil {
			h.fail(w, r, "catalog error", err)
			return
		}
		cols, err := h.Svc.Collections(r.Context())
		if err != nil {
			h.fail(w, r, "catalog error", err)
			return
		}
		heading := e.MustT(loc, "catalog.title")
		meta := theme.PageMeta{Title: heading, Description: e.MustT(loc, "catalog.description"), Route: "catalog"}
		if byCollection {
			heading = active.Label(loc, def)
			meta = theme.PageMeta{Title: heading, Route: "collection", Args: []string{active.Slug}}
		}
		base, err := e.Base(loc, h.SiteName, meta)
		if err != nil {
			h.fail(w, r, "theme error", err)
			return
		}
		vm := theme.CatalogVM{Base: base, Heading: heading, AllActive: !byCollection}
		vm.AllURL, _ = e.Path(loc, "catalog")
		for _, c := range cols {
			p, _ := e.Path(loc, "collection", c.Slug)
			vm.Collections = append(vm.Collections, theme.CollectionLink{Name: c.Label(loc, def), URL: p, Active: byCollection && c.Slug == active.Slug})
		}
		for _, t := range titles {
			p, _ := e.Path(loc, "title", t.Slug)
			c := theme.Card{Name: t.Text(loc, def).Name, URL: p, Year: t.Year, DurationMin: t.DurationMin}
			if len(t.Images) > 0 {
				c.Poster = e.Media(t.Images[0])
			}
			vm.Titles = append(vm.Titles, c)
		}
		h.page(w, r, e, "catalog", loc, vm)
	}
}

func (h handler) title(loc, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		e, err := h.Engine()
		if err != nil {
			h.fail(w, r, "theme error", err)
			return
		}
		def := e.DefaultLocale()
		slug, ok := slugAfter(r, prefix)
		if !ok {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		t, err := h.Svc.Title(r.Context(), slug)
		if errors.Is(err, domain.ErrNotFound) {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		if err != nil {
			h.fail(w, r, "catalog error", err)
			return
		}
		tr := t.Text(loc, def)
		meta := theme.PageMeta{Title: tr.Name, Description: excerpt(tr.Synopsis, 160), OGType: "video.movie", Route: "title", Args: []string{t.Slug}}
		if len(t.Images) > 0 {
			meta.OGImage = t.Images[0]
		}
		base, err := e.Base(loc, h.SiteName, meta)
		if err != nil {
			h.fail(w, r, "theme error", err)
			return
		}
		vm := theme.TitleVM{Base: base, Name: tr.Name, Synopsis: tr.Synopsis, Year: t.Year, DurationMin: t.DurationMin}
		vm.CatalogURL, _ = e.Path(loc, "catalog")
		for _, img := range t.Images {
			vm.Images = append(vm.Images, theme.Image{URL: e.Media(img), Alt: tr.Name})
		}
		for _, c := range t.Credits {
			role := c.Role
			if label, ok := e.T(loc, "role."+c.Role); ok {
				role = label
			}
			vm.Credits = append(vm.Credits, theme.CreditVM{Name: c.Name, Role: role})
		}
		for _, c := range t.Collections {
			p, _ := e.Path(loc, "collection", c.Slug)
			vm.Collections = append(vm.Collections, theme.CollectionLink{Name: c.Label(loc, def), URL: p})
		}
		h.page(w, r, e, "title", loc, vm)
	}
}

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// slugAfter extracts the slug that follows prefix in the once-decoded request path.
// chi's own {slug} value is raw or decoded depending on the request, so it is not used:
// anything that is not a well-formed slug (%2577esele, %25zz, a%2Fb, empty) is not a page.
func slugAfter(r *http.Request, prefix string) (string, bool) {
	slug, ok := strings.CutPrefix(r.URL.Path, prefix)
	return slug, ok && slugRe.MatchString(slug)
}

// excerpt collapses whitespace and cuts at max runes (with an ellipsis).
func excerpt(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

type sitemapURL struct {
	Loc   string        `xml:"loc"`
	Links []sitemapLink `xml:"xhtml:link"`
}

type sitemapLink struct {
	Rel      string `xml:"rel,attr"`
	Hreflang string `xml:"hreflang,attr"`
	Href     string `xml:"href,attr"`
}

func (h handler) sitemap(w http.ResponseWriter, r *http.Request) {
	e, err := h.Engine()
	if err != nil {
		h.fail(w, r, "theme error", err)
		return
	}
	titles, _, err := h.Svc.Titles(r.Context(), "")
	if err != nil {
		h.fail(w, r, "catalog error", err)
		return
	}
	cols, err := h.Svc.Collections(r.Context())
	if err != nil {
		h.fail(w, r, "catalog error", err)
		return
	}
	type route struct {
		name string
		args []string
	}
	routes := []route{{name: "home"}, {name: "catalog"}}
	for _, c := range cols {
		routes = append(routes, route{"collection", []string{c.Slug}})
	}
	for _, t := range titles {
		routes = append(routes, route{"title", []string{t.Slug}})
	}
	var urls []sitemapURL
	for _, rt := range routes {
		var links []sitemapLink
		for _, l := range e.Locales() {
			p, _ := e.Path(l, rt.name, rt.args...)
			links = append(links, sitemapLink{Rel: "alternate", Hreflang: l, Href: e.Abs(p)})
		}
		for _, l := range e.Locales() {
			p, _ := e.Path(l, rt.name, rt.args...)
			urls = append(urls, sitemapURL{Loc: e.Abs(p), Links: links})
		}
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	buf.WriteString(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">` + "\n")
	for _, u := range urls {
		b, err := xml.Marshal(u)
		if err != nil {
			h.fail(w, r, "sitemap error", err)
			return
		}
		buf.WriteString("<url>" + strings.TrimSuffix(strings.TrimPrefix(string(b), "<sitemapURL>"), "</sitemapURL>") + "</url>\n")
	}
	buf.WriteString("</urlset>\n")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (h handler) robots(w http.ResponseWriter, r *http.Request) {
	e, err := h.Engine()
	if err != nil {
		h.fail(w, r, "theme error", err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("User-agent: *\nAllow: /\nSitemap: " + e.Abs("/sitemap.xml") + "\n"))
}

// media serves files below media_dir. os.Root refuses ".." and symlinks that leave the directory.
func (h handler) media() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.MediaDir == "" {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		root, err := os.OpenRoot(h.MediaDir)
		if err != nil {
			h.fail(w, r, "media error", err)
			return
		}
		defer func() { _ = root.Close() }()
		name, err := url.PathUnescape(chi.URLParam(r, "*"))
		if err != nil || name == "" || strings.HasSuffix(name, "/") {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		if !seed.ImageExt(name) {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		f, err := root.Open(name)
		if err != nil {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		defer func() { _ = f.Close() }()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			h.NotFound.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, st.Name(), st.ModTime(), f)
	}
}
