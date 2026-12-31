package web

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
	"github.com/akarso/vod/internal/platform/theme"
	"github.com/akarso/vod/internal/platform/viewer"
)

func (w *Web) renderTheme(rw http.ResponseWriter, r *http.Request, status int, loc, page string, vm any) {
	e, err := w.Engine()
	if err != nil {
		w.fail(rw, r, "theme", err)
		return
	}
	var buf bytes.Buffer
	if err := e.Render(&buf, page, loc, vm); err != nil {
		w.fail(rw, r, "render "+page, err)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.WriteHeader(status)
	_, _ = rw.Write(buf.Bytes())
}

// loginPage renders pages/login.html in the given mode.
// next is a checked return address for the form's hidden field ("" for none).
func (w *Web) loginPage(rw http.ResponseWriter, r *http.Request, loc string, status int, mode, email, errKey, token, next string) {
	e, err := w.Engine()
	if err != nil {
		w.fail(rw, r, "theme", err)
		return
	}
	base, err := e.Base(loc, w.SiteName, theme.PageMeta{Title: e.MustT(loc, "login.title"), Route: "login"})
	if err != nil {
		w.fail(rw, r, "theme", err)
		return
	}
	base.Canonical, base.Hreflang, base.XDefault = "", nil, "" // account pages are not for search engines
	login, _ := e.Path(loc, "login")
	vm := theme.LoginVM{Base: base, Mode: mode, Email: email, Token: token, Action: login, Next: next}
	if mode == "confirm" {
		vm.Action = login + "/verify"
	}
	if errKey != "" {
		vm.Error = e.MustT(loc, errKey)
	}
	w.renderTheme(rw, r, status, loc, "login", vm)
}

func (w *Web) viewerLoginForm(loc string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.loginPage(rw, r, loc, http.StatusOK, "form", "", "", "", w.watchNext(r.URL.Query().Get("next")))
	}
}

// watchNext is raw if it is a player page of this site, else "".
func (w *Web) watchNext(raw string) string {
	e, err := w.Engine()
	if err != nil {
		return ""
	}
	if _, _, ok := e.MatchWatch(raw); !ok {
		return ""
	}
	return raw
}

func (w *Web) localeOf(loc string) (app.Locale, error) {
	e, err := w.Engine()
	if err != nil {
		return app.Locale{}, err
	}
	if loc == e.DefaultLocale() {
		return app.Locale{}, nil
	}
	return app.Locale{Code: loc, PathPrefix: "/" + loc}, nil
}

func (w *Web) viewerLoginSubmit(loc string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(rw, r.Body, 4<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(rw, "bad request", http.StatusBadRequest)
			return
		}
		l, err := w.localeOf(loc)
		if err != nil {
			w.fail(rw, r, "theme", err)
			return
		}
		email, next := r.PostFormValue("email"), w.watchNext(r.PostFormValue("next"))
		switch err := w.Svc.RequestLinkTo(r.Context(), email, domain.ScopeViewer, w.clientIP(r), l, next); {
		case errors.Is(err, domain.ErrInvalidEmail):
			w.loginPage(rw, r, loc, http.StatusUnprocessableEntity, "form", email, "login.error_email", "", next)
		case err != nil:
			w.fail(rw, r, "request link", err)
		default:
			w.loginPage(rw, r, loc, http.StatusOK, "sent", "", "", "", "")
		}
	}
}

func (w *Web) viewerVerifyPage(loc string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("token")
		if token == "" {
			w.loginPage(rw, r, loc, http.StatusOK, "form", "", "login.error_link", "", "")
			return
		}
		w.loginPage(rw, r, loc, http.StatusOK, "confirm", "", "", token, "")
	}
}

func (w *Web) viewerVerifySubmit(loc string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(rw, r.Body, 4<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(rw, "bad request", http.StatusBadRequest)
			return
		}
		session, _, next, err := w.Svc.ConsumeLinkNext(r.Context(), r.PostFormValue("token"), domain.ScopeViewer)
		if errors.Is(err, domain.ErrInvalidLink) {
			w.loginPage(rw, r, loc, http.StatusUnauthorized, "form", "", "login.error_link", "", "")
			return
		}
		if err != nil {
			w.fail(rw, r, "consume link", err)
			return
		}
		w.setCookie(rw, viewerCookie, "/", session, domain.ScopeViewer)
		e, err := w.Engine()
		if err != nil {
			w.fail(rw, r, "theme", err)
			return
		}
		// The stored address is checked again and rebuilt, never echoed.
		to, _ := e.Path(loc, "account")
		if nloc, slug, ok := e.MatchWatch(next); ok {
			to, _ = e.Path(nloc, "watch", slug)
		}
		http.Redirect(rw, r, to, http.StatusSeeOther)
	}
}

func (w *Web) viewerAccount(loc string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		e, err := w.Engine()
		if err != nil {
			w.fail(rw, r, "theme", err)
			return
		}
		login, _ := e.Path(loc, "login")
		c, err := r.Cookie(viewerCookie)
		if err != nil {
			http.Redirect(rw, r, login, http.StatusSeeOther)
			return
		}
		u, err := w.Svc.Authenticate(r.Context(), c.Value, domain.ScopeViewer)
		if err != nil {
			if !errors.Is(err, domain.ErrNoSession) {
				w.fail(rw, r, "authenticate", err)
				return
			}
			w.clearCookie(rw, viewerCookie, "/")
			http.Redirect(rw, r, login, http.StatusSeeOther)
			return
		}
		acct, _ := e.Path(loc, "account")
		base, err := e.Base(loc, w.SiteName, theme.PageMeta{Title: e.MustT(loc, "account.title"), Route: "account"})
		if err != nil {
			w.fail(rw, r, "theme", err)
			return
		}
		base.Canonical, base.Hreflang, base.XDefault = "", nil, ""
		w.renderTheme(rw, r, http.StatusOK, loc, "account", theme.AccountVM{Base: base, Email: u.Email, LogoutURL: acct + "/logout"})
	}
}

func (w *Web) viewerLogout(loc string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.clearCookie(rw, viewerCookie, "/")
		if c, err := r.Cookie(viewerCookie); err == nil {
			if err := w.Svc.Logout(r.Context(), c.Value); err != nil {
				w.fail(rw, r, "logout", err)
				return
			}
		}
		e, err := w.Engine()
		if err != nil {
			w.fail(rw, r, "theme", err)
			return
		}
		login, _ := e.Path(loc, "login")
		http.Redirect(rw, r, login, http.StatusSeeOther)
	}
}

// RequireViewerJSON lets a request through only with a viewer session and
// puts the viewer in the context; otherwise 401 {"error":"auth"}, never a
// redirect (the caller is a script). An invalid viewer cookie is cleared.
func (w *Web) RequireViewerJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		unauth := func() {
			rw.Header().Set("Content-Type", "application/json")
			rw.Header().Set("Cache-Control", "no-store")
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rw, `{"error":"auth"}`+"\n")
		}
		c, err := r.Cookie(viewerCookie)
		if err != nil {
			unauth()
			return
		}
		u, err := w.Svc.Authenticate(r.Context(), c.Value, domain.ScopeViewer)
		if err != nil {
			if !errors.Is(err, domain.ErrNoSession) {
				w.fail(rw, r, "authenticate", err)
				return
			}
			w.clearCookie(rw, viewerCookie, "/")
			unauth()
			return
		}
		next.ServeHTTP(rw, r.WithContext(viewer.With(r.Context(), viewer.Principal{ID: u.ID, Email: u.Email})))
	})
}
