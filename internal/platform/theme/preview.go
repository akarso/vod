package theme

import (
	"bytes"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5/middleware"
)

// PreviewHandler is Handler plus the storefront pages rendered on fixtures (no database):
// the home page, /catalog/, every sample title and collection, /account/login and
// /account in every locale. Other paths go to Handler (static files, themed 404).
func PreviewHandler(get func() (*Engine, error), static fs.FS, siteName string, log *slog.Logger) http.Handler {
	base := Handler(get, static, siteName, log, true)
	e, err := get()
	if err != nil {
		return base
	}
	mux := http.NewServeMux()
	// serve renders the view-model build returns, on the engine of this request.
	serve := func(page, loc string, build func(*Engine) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			eng, err := get()
			var buf bytes.Buffer
			if err == nil {
				var vm any
				if vm, err = build(eng); err == nil {
					err = eng.Render(&buf, page, loc, vm)
				}
			}
			if err != nil {
				log.Error("preview render", "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
				http.Error(w, "render error: "+err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(buf.Bytes())
		}
	}
	fixture := func(page, loc string) http.HandlerFunc {
		return serve(page, loc, func(eng *Engine) (any, error) { return eng.fixture(page, loc, siteName) })
	}
	for _, loc := range e.Locales() {
		mux.HandleFunc("GET "+e.HomePath(loc)+"{$}", fixture("home", loc))
		catalog, _ := e.Path(loc, "catalog")
		mux.HandleFunc("GET "+catalog+"{$}", fixture("catalog", loc))
		for _, ft := range fixtureTitles {
			p, _ := e.Path(loc, "title", ft.slug)
			mux.HandleFunc("GET "+p, serve("title", loc, func(eng *Engine) (any, error) { return eng.fixtureTitle(loc, siteName, ft) }))
		}
		for _, c := range fixtureCollections {
			p, _ := e.Path(loc, "collection", c.slug)
			mux.HandleFunc("GET "+p, serve("catalog", loc, func(eng *Engine) (any, error) { return eng.fixtureCollection(loc, siteName, c.slug) }))
		}
		login, _ := e.Path(loc, "login")
		acct, _ := e.Path(loc, "account")
		mux.HandleFunc("GET "+login, fixture("login", loc))
		mux.HandleFunc("GET "+acct, fixture("account", loc))
	}
	mux.Handle("/", base)
	return mux
}
