package theme

import (
	"io/fs"
	"net/http"
	"strings"
)

// NewStatic builds the /static/ file tree: <theme>/static overlaid on the default
// theme's static files happens in themeFS already; vendored libraries are mounted at "vendor/".
func NewStatic(themeFS, vendor fs.FS) fs.FS {
	sub, err := fs.Sub(themeFS, "static")
	if err != nil {
		sub = emptyFS{}
	}
	return mount{base: sub, prefix: "vendor", fsys: vendor}
}

type emptyFS struct{}

func (emptyFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// mount serves prefix/... from fsys and everything else from base.
type mount struct {
	base   fs.FS
	prefix string
	fsys   fs.FS
}

func (m mount) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if rest, ok := strings.CutPrefix(name, m.prefix+"/"); ok {
		return m.fsys.Open(rest)
	}
	return m.base.Open(name)
}

// Handler serves the storefront pages and /static/. get is called per request so
// `theme:preview` can reload templates; `serve` passes a constant engine.
func Handler(get func() (*Engine, error), static fs.FS, siteName string) http.Handler {
	mux := http.NewServeMux()
	e, err := get()
	if err != nil {
		return errorHandler(err)
	}
	page := func(locale string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			eng, err := get()
			if err != nil {
				http.Error(w, "theme error", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if err := eng.Render(w, "home", locale, eng.HomeVM(locale, siteName)); err != nil {
				http.Error(w, "render error", http.StatusInternalServerError)
			}
		}
	}
	for _, loc := range e.Locales() {
		p := e.HomePath(loc)
		mux.HandleFunc("GET "+p+"{$}", page(loc))
		if p != "/" {
			trimmed := strings.TrimSuffix(p, "/")
			mux.Handle("GET "+trimmed, http.RedirectHandler(p, http.StatusMovedPermanently))
		}
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", noDirListing(http.FileServerFS(static))))
	return mux
}

func errorHandler(err error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "theme error: "+err.Error(), http.StatusInternalServerError)
	})
}

// noDirListing returns 404 for directory paths instead of an index.
func noDirListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
