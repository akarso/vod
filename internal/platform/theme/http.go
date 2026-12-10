package theme

import (
	"bytes"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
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
func Handler(get func() (*Engine, error), static fs.FS, siteName string, log *slog.Logger, debug bool) http.Handler {
	mux := http.NewServeMux()
	e, err := get()
	if err != nil {
		return errorHandler(log, err, debug)
	}
	page := func(locale string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fail := func(msg string, err error) {
				log.Error(msg, "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
				if debug {
					http.Error(w, msg+": "+err.Error(), http.StatusInternalServerError)
					return
				}
				http.Error(w, msg, http.StatusInternalServerError)
			}
			eng, err := get()
			if err != nil {
				fail("theme error", err)
				return
			}
			var buf bytes.Buffer
			if err := eng.Render(&buf, "home", locale, eng.HomeVM(locale, siteName)); err != nil {
				fail("render error", err)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(buf.Bytes())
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
	mux.Handle("GET /", NotFoundHandler(get, siteName, log, debug))
	mux.Handle("GET /static/", http.StripPrefix("/static/", noDirListing(http.FileServerFS(static))))
	return mux
}

func errorHandler(log *slog.Logger, err error, debug bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Error("theme error", "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
		msg := "theme error"
		if debug {
			msg += ": " + err.Error()
		}
		http.Error(w, msg, http.StatusInternalServerError)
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

// LocaleOfPath returns the locale a URL path belongs to: its first segment when that is
// a non-default locale of the theme, the default locale otherwise.
func (e *Engine) LocaleOfPath(p string) string {
	if first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/"); first != "" && first != e.defaultLoc && e.supports(first) {
		return first
	}
	return e.defaultLoc
}

// NotFoundHandler renders the theme's 404 page (status 404) in the locale of the request path.
func NotFoundHandler(get func() (*Engine, error), siteName string, log *slog.Logger, debug bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eng, err := get()
		var buf bytes.Buffer
		if err == nil {
			loc := eng.LocaleOfPath(r.URL.Path)
			err = eng.Render(&buf, "notfound", loc, eng.NotFoundVM(loc, siteName))
		}
		if err != nil {
			log.Error("render 404", "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
			if debug {
				http.Error(w, "not found (and the 404 page failed: "+err.Error()+")", http.StatusNotFound)
				return
			}
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(buf.Bytes())
	})
}
