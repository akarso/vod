package theme

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/akarso/vod/internal/platform/i18n"
)

// Engine renders theme pages. Templates are parsed once; each Render clones the
// parsed set to bind the locale-specific template functions.
type Engine struct {
	manifest   Manifest
	bundle     *i18n.Bundle
	static     fs.FS
	live       bool     // re-hash assets on every call (theme:preview)
	hashes     sync.Map // asset path -> hash
	defaultLoc string
	pages      map[string]*template.Template
}

// NewEngine parses the theme. The default locale comes from the bundle; static is the
// /static/ file tree, used to version asset URLs by content hash.
// It fails (and the app must not start) when the contract version is incompatible,
// required files are missing, the default locale is not in the theme's locales, or a
// template does not parse.
func NewEngine(themeFS fs.FS, bundle *i18n.Bundle, static fs.FS) (*Engine, error) {
	m, err := LoadManifest(themeFS)
	if err != nil {
		return nil, err
	}
	if m.Contract != ContractVersion {
		return nil, fmt.Errorf("theme %q: contract %d is not supported (this binary implements contract %d)", m.Name, m.Contract, ContractVersion)
	}
	if !slices.Contains(m.Locales, bundle.Default()) {
		return nil, fmt.Errorf("theme %q: default locale %q is not in theme locales %v", m.Name, bundle.Default(), m.Locales)
	}
	for _, f := range requiredFiles {
		if _, err := fs.Stat(themeFS, f); err != nil {
			return nil, fmt.Errorf("theme %q: required file %s: %w", m.Name, f, err)
		}
	}
	e := &Engine{
		manifest:   m,
		bundle:     bundle,
		static:     static,
		defaultLoc: bundle.Default(),
		pages:      map[string]*template.Template{},
	}

	shared, err := globAll(themeFS, "layouts/*.html", "partials/*.html")
	if err != nil {
		return nil, err
	}
	pageFiles, err := fs.Glob(themeFS, "pages/*.html")
	if err != nil {
		return nil, err
	}
	for _, pf := range pageFiles {
		t := template.New("root").Funcs(e.funcs(e.defaultLoc))
		for _, f := range append(slices.Clone(shared), pf) {
			src, err := fs.ReadFile(themeFS, f)
			if err != nil {
				return nil, fmt.Errorf("theme %q: read %s: %w", m.Name, f, err)
			}
			if _, err := t.New(f).Parse(string(src)); err != nil {
				return nil, fmt.Errorf("theme %q: %s: %w", m.Name, f, err)
			}
		}
		name := strings.TrimSuffix(path.Base(pf), ".html")
		e.pages[name] = t
	}
	return e, nil
}

func globAll(fsys fs.FS, patterns ...string) ([]string, error) {
	var out []string
	for _, p := range patterns {
		m, err := fs.Glob(fsys, p)
		if err != nil {
			return nil, err
		}
		out = append(out, m...)
	}
	return out, nil
}

// WithLiveAssets makes asset hashes follow file changes on every render (for theme:preview).
// Without it hashes are computed once per asset and cached.
func (e *Engine) WithLiveAssets() *Engine {
	e.live = true
	return e
}

func (e *Engine) Manifest() Manifest { return e.manifest }
func (e *Engine) Locales() []string  { return e.manifest.Locales }

func (e *Engine) supports(locale string) bool { return slices.Contains(e.manifest.Locales, locale) }

// HomePath is the URL path of the home page: "/" for the default locale, "/<locale>/" otherwise.
func (e *Engine) HomePath(locale string) string {
	if locale == e.defaultLoc {
		return "/"
	}
	return "/" + locale + "/"
}

// HomeVM builds the home page view-model for a locale.
func (e *Engine) HomeVM(locale, siteName string) HomeVM {
	b := Base{SiteName: siteName, Locale: locale, Title: e.bundle.T(locale, "home.title")}
	for _, l := range e.manifest.Locales {
		if l != locale {
			b.AltLocales = append(b.AltLocales, LocaleLink{Locale: l, Name: e.bundle.T(l, "locale.name"), URL: e.HomePath(l)})
		}
	}
	return HomeVM{Base: b}
}

// Fixture returns an example view-model for a contract page.
func (e *Engine) Fixture(page, locale string) (any, error) {
	switch page {
	case "home":
		return e.HomeVM(locale, "VOD"), nil
	}
	return nil, fmt.Errorf("theme: no fixture for page %q", page)
}

// Render writes the page to w. Nothing is written when rendering fails.
func (e *Engine) Render(w io.Writer, page, locale string, vm any) error {
	if !e.supports(locale) {
		return fmt.Errorf("theme: unsupported locale %q", locale)
	}
	tpl, ok := e.pages[page]
	if !ok {
		return fmt.Errorf("theme: unknown page %q", page)
	}
	c, err := tpl.Clone()
	if err != nil {
		return err
	}
	c.Funcs(e.funcs(locale))
	var buf bytes.Buffer
	if err := c.ExecuteTemplate(&buf, "layouts/base.html", vm); err != nil {
		return fmt.Errorf("theme: render %s [%s]: %w", page, locale, err)
	}
	_, err = w.Write(buf.Bytes())
	return err
}
