package theme

import (
	"bytes"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5/middleware"
)

// PreviewHandler is Handler plus the catalog pages rendered on fixtures (no database):
// /catalog/, /collections/sample, /catalog/sample, /account/login and /account in every locale.
func PreviewHandler(get func() (*Engine, error), static fs.FS, siteName string, log *slog.Logger) http.Handler {
	base := Handler(get, static, siteName, log, true)
	e, err := get()
	if err != nil {
		return base
	}
	mux := http.NewServeMux()
	serve := func(page, loc string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			eng, err := get()
			var buf bytes.Buffer
			if err == nil {
				var vm any
				if vm, err = eng.Fixture(page, loc); err == nil {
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
	for _, loc := range e.Locales() {
		catalog, _ := e.Path(loc, "catalog")
		coll, _ := e.Path(loc, "collection", "sample")
		title, _ := e.Path(loc, "title", "sample")
		mux.HandleFunc("GET "+catalog+"{$}", serve("catalog", loc))
		mux.HandleFunc("GET "+coll, serve("catalog", loc))
		mux.HandleFunc("GET "+title, serve("title", loc))
		login, _ := e.Path(loc, "login")
		acct, _ := e.Path(loc, "account")
		mux.HandleFunc("GET "+login, serve("login", loc))
		mux.HandleFunc("GET "+acct, serve("account", loc))
	}
	mux.Handle("/", base)
	return mux
}
