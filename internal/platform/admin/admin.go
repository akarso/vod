// Package admin renders the admin panel (SSR, embedded in the binary) and carries the
// signed-in admin through the request context.
package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/akarso/vod/internal/platform/i18n"
)

// NavItem is a link of the panel's menu.
type NavItem struct {
	Label  string
	URL    string
	Active bool
}

// Base is embedded in every admin page view-model.
type Base struct {
	Title    string
	SiteName string
	Locale   string
	User     string // e-mail of the signed-in admin; empty on the login pages
	Nav      []NavItem
}

// Renderer renders admin pages. Pages live in <fs>/pages, the layout in layouts/base.html,
// texts in locales/<code>.yaml, static files in static/ (plus vendor/ mounted by the caller).
type Renderer struct {
	locale string
	bundle *i18n.Bundle
	static fs.FS
	pages  map[string]*template.Template
	hashes sync.Map
}

// New parses the panel. static is the /admin/static/ file tree (used by the asset func).
func New(adminFS fs.FS, static fs.FS, defaultLocale string) (*Renderer, error) {
	bundle, err := i18n.Load(defaultLocale, []fs.FS{adminFS})
	if err != nil {
		return nil, err
	}
	r := &Renderer{locale: defaultLocale, bundle: bundle, static: static, pages: map[string]*template.Template{}}
	layout, err := fs.ReadFile(adminFS, "layouts/base.html")
	if err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	files, err := fs.Glob(adminFS, "pages/*.html")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		src, err := fs.ReadFile(adminFS, f)
		if err != nil {
			return nil, err
		}
		t := template.New("root").Funcs(r.funcs())
		if _, err := t.New("layout").Parse(string(layout)); err != nil {
			return nil, fmt.Errorf("admin: layouts/base.html: %w", err)
		}
		if _, err := t.New(f).Parse(string(src)); err != nil {
			return nil, fmt.Errorf("admin: %s: %w", f, err)
		}
		r.pages[strings.TrimSuffix(path.Base(f), ".html")] = t
	}
	return r, nil
}

// Locale is the language of the panel (the installation's default locale).
func (r *Renderer) Locale() string { return r.locale }

// T translates a key in the panel's language.
func (r *Renderer) T(key string) string { return r.bundle.T(r.locale, key) }

func (r *Renderer) funcs() template.FuncMap {
	return template.FuncMap{
		"t": func(key string) string { return r.bundle.T(r.locale, key) },
		"asset": func(p string) (string, error) {
			if !fs.ValidPath(p) || p == "." {
				return "", fmt.Errorf("asset: invalid path %q", p)
			}
			if h, ok := r.hashes.Load(p); ok {
				return "/admin/static/" + p + "?v=" + h.(string), nil
			}
			b, err := fs.ReadFile(r.static, p)
			if err != nil {
				return "", fmt.Errorf("asset: %w", err)
			}
			sum := sha256.Sum256(b)
			h := hex.EncodeToString(sum[:])[:10]
			r.hashes.Store(p, h)
			return "/admin/static/" + p + "?v=" + h, nil
		},
	}
}

// Render writes the page; nothing is written when rendering fails.
func (r *Renderer) Render(w io.Writer, page string, vm any) error {
	t, ok := r.pages[page]
	if !ok {
		return fmt.Errorf("admin: unknown page %q", page)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", vm); err != nil {
		return fmt.Errorf("admin: render %s: %w", page, err)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// Check renders every page with an empty view-model of the given base (startup self-test).
func (r *Renderer) Check() error {
	type vm struct {
		Base
		Mode, Email, Error, Token string
	}
	for name := range r.pages {
		if err := r.Render(io.Discard, name, vm{Base: Base{Title: name, SiteName: "VOD", Locale: r.locale}}); err != nil {
			return err
		}
	}
	return nil
}

type principalKey struct{}

// Principal is the signed-in admin.
type Principal struct {
	ID    string
	Email string
	Role  string
}

// WithPrincipal stores the admin in the context.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the admin set by the auth middleware.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
