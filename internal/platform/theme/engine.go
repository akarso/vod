package theme

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	ttemplate "text/template"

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
	baseURL    string
	accounts   bool
	emailHTML  map[string]*template.Template
	emailText  map[string]*ttemplate.Template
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
		emailHTML:  map[string]*template.Template{},
		emailText:  map[string]*ttemplate.Template{},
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
	if err := e.parseEmails(themeFS); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Engine) parseEmails(themeFS fs.FS) error {
	for _, name := range ContractEmails {
		src, err := fs.ReadFile(themeFS, "emails/"+name+".html")
		if err != nil {
			return fmt.Errorf("theme %q: %w", e.manifest.Name, err)
		}
		h, err := template.New(name + ".html").Funcs(e.funcs(e.defaultLoc)).Parse(string(src))
		if err != nil {
			return fmt.Errorf("theme %q: emails/%s.html: %w", e.manifest.Name, name, err)
		}
		e.emailHTML[name] = h
		src, err = fs.ReadFile(themeFS, "emails/"+name+".txt")
		if err != nil {
			return fmt.Errorf("theme %q: %w", e.manifest.Name, err)
		}
		t, err := ttemplate.New(name + ".txt").Funcs(ttemplate.FuncMap(e.funcs(e.defaultLoc))).Parse(string(src))
		if err != nil {
			return fmt.Errorf("theme %q: emails/%s.txt: %w", e.manifest.Name, name, err)
		}
		e.emailText[name] = t
	}
	return nil
}

// RenderEmail renders a contract e-mail: subject (from email.<name>.subject), text and HTML.
func (e *Engine) RenderEmail(name, locale string, vm EmailVM) (subject, text, html string, err error) {
	if !e.supports(locale) {
		return "", "", "", fmt.Errorf("theme: unsupported locale %q", locale)
	}
	h, ok := e.emailHTML[name]
	if !ok {
		return "", "", "", fmt.Errorf("theme: unknown e-mail %q", name)
	}
	hc, err := h.Clone()
	if err != nil {
		return "", "", "", err
	}
	hc.Funcs(e.funcs(locale))
	tc, err := e.emailText[name].Clone()
	if err != nil {
		return "", "", "", err
	}
	tc.Funcs(ttemplate.FuncMap(e.funcs(locale)))
	var hb, tb bytes.Buffer
	if err := hc.Execute(&hb, vm); err != nil {
		return "", "", "", fmt.Errorf("theme: render emails/%s.html [%s]: %w", name, locale, err)
	}
	if err := tc.Execute(&tb, vm); err != nil {
		return "", "", "", fmt.Errorf("theme: render emails/%s.txt [%s]: %w", name, locale, err)
	}
	return e.bundle.T(locale, "email."+name+".subject"), tb.String(), hb.String(), nil
}

// WithAccounts says whether viewer accounts are enabled (shows the account link in the header).
func (e *Engine) WithAccounts(on bool) *Engine {
	e.accounts = on
	return e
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

// WithBaseURL sets the public origin ("https://host", no trailing slash) used for absolute URLs.
func (e *Engine) WithBaseURL(u string) *Engine {
	e.baseURL = u
	return e
}

// Locale prefix of URL paths: none for the default locale.
func (e *Engine) prefix(locale string) string {
	if locale == e.defaultLoc {
		return ""
	}
	return "/" + locale
}

// Path is the URL path of a named route in a locale. Routes: home, catalog,
// collection <slug>, title <slug>, login, account. Unknown route or missing argument is an error.
func (e *Engine) Path(locale, route string, args ...string) (string, error) {
	need := map[string]int{"home": 0, "catalog": 0, "collection": 1, "title": 1, "watch": 1, "login": 0, "account": 0}
	n, ok := need[route]
	if !ok {
		return "", fmt.Errorf("url: unknown route %q", route)
	}
	if len(args) != n {
		return "", fmt.Errorf("url: route %q takes %d argument(s), got %d", route, n, len(args))
	}
	p := e.prefix(locale)
	switch route {
	case "home":
		return p + "/", nil
	case "catalog":
		return p + "/catalog/", nil
	case "login":
		return p + "/account/login", nil
	case "account":
		return p + "/account", nil
	case "collection":
		return p + "/collections/" + url.PathEscape(args[0]), nil
	case "watch":
		return p + "/catalog/" + url.PathEscape(args[0]) + "/watch", nil
	}
	return p + "/catalog/" + url.PathEscape(args[0]), nil
}

// watchSlug is the catalog's slug rule (catalog/domain.ValidSlug), copied:
// platform does not import modules. TestWatchSlugMatchesCatalog pins the two.
var watchSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// MaxNext is the longest return address accepted after sign-in.
const MaxNext = 512

// MatchWatch reports whether raw is exactly the player page of a title on
// this site, as Path(locale, "watch", slug) builds it: the only place a
// viewer may be sent back to after sign-in. Anything else (another host,
// a query, a fragment, an escape, a backslash, a control byte, a trailing
// slash, the default locale's prefix) is refused.
func (e *Engine) MatchWatch(raw string) (locale, slug string, ok bool) {
	if len(raw) > MaxNext || !strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, '\\') {
		return "", "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", "", false
		}
	}
	if u, err := url.Parse(raw); err != nil || u.Host != "" || u.Path != raw {
		return "", "", false
	}
	seg := strings.Split(raw[1:], "/")
	locale = e.defaultLoc
	if len(seg) == 4 && seg[0] != e.defaultLoc && e.supports(seg[0]) {
		locale, seg = seg[0], seg[1:]
	}
	if len(seg) != 3 || seg[0] != "catalog" || seg[2] != "watch" || !watchSlug.MatchString(seg[1]) {
		return "", "", false
	}
	return locale, seg[1], true
}

// HomePath is the URL path of the home page: "/" for the default locale, "/<locale>/" otherwise.
func (e *Engine) HomePath(locale string) string {
	p, _ := e.Path(locale, "home")
	return p
}

// Abs makes a path absolute with the configured base URL (the path itself when none is set).
func (e *Engine) Abs(path string) string { return e.baseURL + path }

// Media is the URL of a file below media_dir.
func (e *Engine) Media(p string) string { return "/media/" + escapePath(p) }

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// T translates a key; ok is false when no layer has it (the key itself is returned).
func (e *Engine) T(locale, key string) (string, bool) {
	v := e.bundle.T(locale, key)
	return v, v != key
}

// PageMeta describes a page for Base.
type PageMeta struct {
	Title       string
	Description string
	OGType      string
	OGImage     string   // media path or "" (made absolute)
	Route       string   // route name for Path
	Args        []string // route arguments (the same in every locale)
	// Locales lists the locales that have real content for this page (nil = all of the theme's).
	// A page served in a locale outside the list is a fallback: its canonical URL is the
	// CanonicalLocale one and it is not announced in hreflang.
	Locales         []string
	CanonicalLocale string // "" = the page's own locale
}

// Base builds the common view-model fields, including hreflang alternates.
func (e *Engine) Base(locale, siteName string, m PageMeta) (Base, error) {
	canonLoc := m.CanonicalLocale
	if canonLoc == "" {
		canonLoc = locale
	}
	canon, err := e.Path(canonLoc, m.Route, m.Args...)
	if err != nil {
		return Base{}, err
	}
	def, _ := e.Path(e.defaultLoc, m.Route, m.Args...)
	b := Base{SiteName: siteName, Locale: locale, Title: m.Title, Description: m.Description, Accounts: e.accounts,
		Canonical: e.Abs(canon), OGType: m.OGType, XDefault: e.Abs(def)}
	if b.OGType == "" {
		b.OGType = "website"
	}
	if m.OGImage != "" {
		b.OGImage = e.Abs(e.Media(m.OGImage))
	}
	for _, l := range e.manifest.Locales {
		p, _ := e.Path(l, m.Route, m.Args...)
		link := LocaleLink{Locale: l, Name: e.bundle.T(l, "locale.name"), URL: p, AbsURL: e.Abs(p)}
		if l != locale {
			b.AltLocales = append(b.AltLocales, link)
		}
		if m.Locales == nil || slices.Contains(m.Locales, l) {
			b.Hreflang = append(b.Hreflang, link)
		}
	}
	return b, nil
}

// HomeVM builds the home page view-model for a locale.
func (e *Engine) HomeVM(locale, siteName string) HomeVM {
	b, _ := e.Base(locale, siteName, PageMeta{Title: e.bundle.T(locale, "home.title"), Description: e.bundle.T(locale, "home.lead"), Route: "home"})
	return HomeVM{Base: b}
}

// NotFoundVM builds the 404 page view-model.
func (e *Engine) NotFoundVM(locale, siteName string) NotFoundVM {
	b, _ := e.Base(locale, siteName, PageMeta{Title: e.bundle.T(locale, "notfound.title"), Route: "home"})
	b.Canonical, b.XDefault, b.Hreflang = "", "", nil // an error page is not a canonical document
	return NotFoundVM{Base: b}
}

// Fixture returns an example view-model for a contract page.
func (e *Engine) Fixture(page, locale string) (any, error) {
	return e.fixture(page, locale, previewSite)
}

// fixture is Fixture with the site name shown in the header.
func (e *Engine) fixture(page, locale, site string) (any, error) {
	switch page {
	case "home":
		return e.fixtureHome(locale, site), nil
	case "notfound":
		return e.NotFoundVM(locale, site), nil
	case "catalog":
		b, err := e.Base(locale, site, PageMeta{Title: e.bundle.T(locale, "catalog.title"), Route: "catalog"})
		if err != nil {
			return nil, err
		}
		cp, _ := e.Path(locale, "catalog")
		return CatalogVM{Base: b, Heading: e.bundle.T(locale, "catalog.title"), AllURL: cp, AllActive: true,
			Titles: e.fixtureCards(locale), Collections: e.fixtureCollectionLinks(locale)}, nil
	case "login":
		b, err := e.Base(locale, site, PageMeta{Title: e.bundle.T(locale, "login.title"), Route: "login"})
		if err != nil {
			return nil, err
		}
		return LoginVM{Base: b, Mode: "form", Action: "/account/login", Next: "/catalog/wesele/watch"}, nil
	case "account":
		b, err := e.Base(locale, site, PageMeta{Title: e.bundle.T(locale, "account.title"), Route: "account"})
		if err != nil {
			return nil, err
		}
		return AccountVM{Base: b, Email: "jan@example.pl", LogoutURL: "/account/logout"}, nil
	case "title":
		return e.fixtureTitle(locale, site, fixtureTitles[0])
	}
	return nil, fmt.Errorf("theme: no fixture for page %q", page)
}

// FixtureEmail returns an example e-mail view-model.
func (e *Engine) FixtureEmail(locale string) EmailVM {
	return EmailVM{SiteName: "VOD", Locale: locale, Link: e.Abs("/account/login/verify?token=EXAMPLE"), ExpiresMinutes: 15}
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

// DefaultLocale is the locale served without a URL prefix and used as the text fallback.
func (e *Engine) DefaultLocale() string { return e.defaultLoc }

// MustT is T without the ok flag (the key itself when missing).
func (e *Engine) MustT(locale, key string) string { return e.bundle.T(locale, key) }
