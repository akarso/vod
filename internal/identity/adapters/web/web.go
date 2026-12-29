// Package web is the identity module's HTTP adapter: admin sign-in and panel entry, and
// (behind a flag) the viewer's sign-in and account pages.
package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/logx"
	"github.com/akarso/vod/internal/platform/theme"
)

const (
	adminCookie  = "vod_admin"
	viewerCookie = "vod_session"
)

// Deps are what the adapter needs from the composition root.
type Deps struct {
	Svc            *app.Service
	Admin          *admin.Renderer
	AdminStatic    fs.FS                         // the /admin/static/ tree
	Engine         func() (*theme.Engine, error) // viewer pages; may be nil when ViewerAccounts is off
	SiteName       string
	ViewerAccounts bool
	BaseURL        string // https => Secure cookies
	NotFound       http.Handler
	TrustedProxies []netip.Prefix // peers whose X-Real-IP is believed
	Log            *slog.Logger
	// AdminRoutes registers other modules' panel pages under /admin, behind
	// RequireAdmin and the panel's cache headers. POST routes add SameOrigin.
	AdminRoutes func(r chi.Router)
	// AdminJSONRoutes registers other modules' JSON endpoints under /admin, behind
	// RequireAdminJSON (401 instead of a redirect) and the panel's cache headers.
	AdminJSONRoutes func(r chi.Router)
}

// Web registers the routes.
type Web struct {
	Deps
	errs *logx.Throttle // server-side deadlines: one Error line per 10 s, not one per request
}

func New(d Deps) *Web { return &Web{Deps: d, errs: &logx.Throttle{Every: 10 * time.Second}} }

func (w *Web) secure() bool {
	u, err := url.Parse(w.BaseURL)
	return err == nil && strings.EqualFold(u.Scheme, "https")
}

// Mount registers admin routes and, when enabled, viewer routes.
func (w *Web) Mount(r chi.Router) error {
	r.Route("/admin", func(r chi.Router) {
		r.Use(noStore, middleware.NoCache, frameDeny)
		r.Handle("/static/*", http.StripPrefix("/admin/static/", noListing(http.FileServerFS(w.AdminStatic))))
		r.Get("/login", w.adminLoginForm)
		r.With(w.SameOrigin).Post("/login", w.adminLoginSubmit)
		r.With(originReferrer).Get("/login/verify", w.adminVerifyPage)
		r.With(w.SameOrigin).Post("/login/verify", w.adminVerifySubmit)
		r.With(w.SameOrigin).Post("/logout", w.adminLogout)
		r.With(w.RequireAdmin).Get("/", w.adminDashboard)
		if w.AdminRoutes != nil {
			r.Group(func(r chi.Router) {
				r.Use(w.RequireAdmin)
				w.AdminRoutes(r)
			})
		}
		if w.AdminJSONRoutes != nil {
			r.Group(func(r chi.Router) {
				r.Use(w.RequireAdminJSON)
				w.AdminJSONRoutes(r)
			})
		}
	})
	if !w.ViewerAccounts {
		return nil
	}
	e, err := w.Engine()
	if err != nil {
		return err
	}
	for _, loc := range e.Locales() {
		l := loc
		login, err := e.Path(l, "login")
		if err != nil {
			return err
		}
		acct, err := e.Path(l, "account")
		if err != nil {
			return err
		}
		r.With(noStore).Get(login, w.viewerLoginForm(l))
		r.With(w.SameOrigin, noStore).Post(login, w.viewerLoginSubmit(l))
		r.With(originReferrer, noStore).Get(login+"/verify", w.viewerVerifyPage(l))
		r.With(w.SameOrigin, noStore).Post(login+"/verify", w.viewerVerifySubmit(l))
		r.With(noStore).Get(acct, w.viewerAccount(l))
		r.With(w.SameOrigin, noStore).Post(acct+"/logout", w.viewerLogout(l))
	}
	return nil
}

// ---- middleware ---------------------------------------------------------------------

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(rw, r)
	})
}

func frameDeny(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(rw, r)
	})
}

// originReferrer keeps a token in the URL from leaking through the Referer header:
// requests from the page carry at most the site's origin, never its path or query.
// Not no-referrer: with it the browser sends the page's own form with "Origin: null",
// and over plain HTTP on a host name (no Sec-Fetch-Site there) SameOrigin refuses it.
func originReferrer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Referrer-Policy", "strict-origin")
		next.ServeHTTP(rw, r)
	})
}

// SameOrigin rejects cross-site POSTs (CSRF) on top of SameSite=Lax cookies: the browser's
// Sec-Fetch-Site, or else the Origin header, must say same origin. Origin matches when it
// equals the configured public origin (scheme, host and port) or the request's own Host.
// A POST without either header is not from a browser form and is refused.
// Other modules' panel POST routes use it too.
func (w *Web) SameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ok := false
		switch r.Header.Get("Sec-Fetch-Site") {
		case "same-origin":
			ok = true
		case "":
			if o := r.Header.Get("Origin"); o != "" {
				if w.originOK(o, r.Host) {
					ok = true
				}
			}
		}
		if !ok {
			http.Error(rw, "cross-site request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(rw, r)
	})
}

func noListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(rw, r)
			return
		}
		next.ServeHTTP(rw, r)
	})
}

// RequireAdmin lets only signed-in admins through and puts them in the context
// (admin.PrincipalFrom). Other modules' admin routes use it.
func (w *Web) RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(adminCookie)
		if err != nil {
			http.Redirect(rw, r, "/admin/login", http.StatusSeeOther)
			return
		}
		u, err := w.Svc.Authenticate(r.Context(), c.Value, domain.ScopeAdmin)
		if err != nil {
			if !errors.Is(err, domain.ErrNoSession) {
				w.fail(rw, r, "authenticate", err)
				return
			}
			w.clearCookie(rw, adminCookie, "/admin")
			http.Redirect(rw, r, "/admin/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(rw, r.WithContext(admin.WithPrincipal(r.Context(), admin.Principal{ID: u.ID, Email: u.Email, Role: string(u.Role)})))
	})
}

// RequireAdminJSON is RequireAdmin for fetch() callers: no session (or no
// admin role any more) is a 401 {"error":"auth"}, not a redirect.
func (w *Web) RequireAdminJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		unauth := func() {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rw, `{"error":"auth"}`+"\n")
		}
		c, err := r.Cookie(adminCookie)
		if err != nil {
			unauth()
			return
		}
		u, err := w.Svc.Authenticate(r.Context(), c.Value, domain.ScopeAdmin)
		if err != nil {
			if !errors.Is(err, domain.ErrNoSession) {
				w.fail(rw, r, "authenticate", err)
				return
			}
			w.clearCookie(rw, adminCookie, "/admin")
			unauth()
			return
		}
		next.ServeHTTP(rw, r.WithContext(admin.WithPrincipal(r.Context(), admin.Principal{ID: u.ID, Email: u.Email, Role: string(u.Role)})))
	})
}

// ---- helpers ------------------------------------------------------------------------

func (w *Web) fail(rw http.ResponseWriter, r *http.Request, msg string, err error) {
	if r.Context().Err() != nil {
		// The client went away: nobody reads the answer, and a flood of dropped connections
		// must not become a flood of Error lines. A server-side deadline (a query or pool
		// timeout) is not this: it is logged below.
		http.Error(rw, "request cancelled", http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if ok, skipped := w.errs.Allow(msg); ok {
			w.Log.Error(msg, "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err, "not_logged_since_last", skipped)
		}
		rw.Header().Set("Retry-After", "30")
		http.Error(rw, "temporarily unavailable, try again shortly", http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, app.ErrUnavailable) {
		rw.Header().Set("Retry-After", "30")
		http.Error(rw, "temporarily unavailable, try again shortly", http.StatusServiceUnavailable)
		return
	}
	w.Log.Error(msg, "request_id", middleware.GetReqID(r.Context()), "path", r.URL.Path, "error", err)
	http.Error(rw, "internal error", http.StatusInternalServerError)
}

func (w *Web) setCookie(rw http.ResponseWriter, name, path, value string, scope domain.Scope) {
	http.SetCookie(rw, &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: w.secure(),
		SameSite: http.SameSiteLaxMode, MaxAge: int(w.Svc.SessionTTL(scope).Seconds())})
}

func (w *Web) clearCookie(rw http.ResponseWriter, name, path string) {
	http.SetCookie(rw, &http.Cookie{Name: name, Value: "", Path: path, HttpOnly: true, Secure: w.secure(), SameSite: http.SameSiteLaxMode, MaxAge: -1})
}

// clientIP is the address limits are keyed on: the peer, or, when the peer is a trusted
// proxy, the X-Real-IP it set. IPv6 is reduced to its /64.
func (w *Web) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown" // one shared bucket for unparsable peers, not one per garbage value
	}
	peer = peer.Unmap().WithZone("")
	ip := peer
	if w.trusted(peer) {
		if real, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
			ip = real.Unmap().WithZone("")
		}
	}
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip.String()
}

func (w *Web) trusted(a netip.Addr) bool {
	for _, p := range w.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (w *Web) render(rw http.ResponseWriter, r *http.Request, status int, page string, vm any) {
	var buf bytes.Buffer
	if err := w.Admin.Render(&buf, page, vm); err != nil {
		w.fail(rw, r, "render admin page", err)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.WriteHeader(status)
	_, _ = rw.Write(buf.Bytes())
}

// ---- admin --------------------------------------------------------------------------

type adminLoginVM struct {
	admin.Base
	Mode  string
	Email string
	Error string
	Token string
}

func (w *Web) adminBase(title string) admin.Base {
	return admin.Base{Title: title, SiteName: w.SiteName, Locale: w.Admin.Locale()}
}

func (w *Web) adminLogin(rw http.ResponseWriter, r *http.Request, status int, mode, email, errKey, token string) {
	vm := adminLoginVM{Base: w.adminBase(w.Admin.T("login.title")), Mode: mode, Email: email, Token: token}
	if errKey != "" {
		vm.Error = w.Admin.T(errKey)
	}
	w.render(rw, r, status, "login", vm)
}

func (w *Web) adminLoginForm(rw http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(adminCookie); err == nil {
		if _, err := w.Svc.Authenticate(r.Context(), c.Value, domain.ScopeAdmin); err == nil {
			http.Redirect(rw, r, "/admin/", http.StatusSeeOther)
			return
		}
	}
	w.adminLogin(rw, r, http.StatusOK, "form", "", "", "")
}

func (w *Web) adminLoginSubmit(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(rw, "bad request", http.StatusBadRequest)
		return
	}
	email := r.PostFormValue("email")
	err := w.Svc.RequestLink(r.Context(), email, domain.ScopeAdmin, w.clientIP(r), app.Locale{})
	switch {
	case errors.Is(err, domain.ErrInvalidEmail):
		w.adminLogin(rw, r, http.StatusUnprocessableEntity, "form", email, "login.error_email", "")
	case err != nil:
		w.fail(rw, r, "request link", err)
	default:
		w.adminLogin(rw, r, http.StatusOK, "sent", "", "", "") // same answer whether or not a mail went out
	}
}

func (w *Web) adminVerifyPage(rw http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		w.adminLogin(rw, r, http.StatusOK, "form", "", "login.error_link", "")
		return
	}
	// Opening the link only shows a button: the token is spent by the POST, so mail
	// scanners that fetch links do not burn it.
	w.adminLogin(rw, r, http.StatusOK, "confirm", "", "", token)
}

func (w *Web) adminVerifySubmit(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(rw, "bad request", http.StatusBadRequest)
		return
	}
	session, _, err := w.Svc.ConsumeLink(r.Context(), r.PostFormValue("token"), domain.ScopeAdmin)
	if errors.Is(err, domain.ErrInvalidLink) {
		w.adminLogin(rw, r, http.StatusUnauthorized, "form", "", "login.error_link", "")
		return
	}
	if err != nil {
		w.fail(rw, r, "consume link", err)
		return
	}
	w.setCookie(rw, adminCookie, "/admin", session, domain.ScopeAdmin)
	http.Redirect(rw, r, "/admin/", http.StatusSeeOther)
}

func (w *Web) adminLogout(rw http.ResponseWriter, r *http.Request) {
	w.clearCookie(rw, adminCookie, "/admin") // gone from the browser even if the database call fails
	if c, err := r.Cookie(adminCookie); err == nil {
		if err := w.Svc.Logout(r.Context(), c.Value); err != nil {
			w.fail(rw, r, "logout", err)
			return
		}
	}
	http.Redirect(rw, r, "/admin/login", http.StatusSeeOther)
}

type dashboardVM struct{ admin.Base }

func (w *Web) adminDashboard(rw http.ResponseWriter, r *http.Request) {
	p, _ := admin.PrincipalFrom(r.Context())
	b := w.adminBase(w.Admin.T("dashboard.title"))
	b.User = p.Email
	b.Nav = w.Admin.Nav(r.URL.Path)
	w.render(rw, r, http.StatusOK, "dashboard", dashboardVM{b})
}

// originOK: an Origin header is same-origin when its scheme is the public one and its host
// is the public host or the host the request came to (case-insensitive).
func (w *Web) originOK(origin, host string) bool {
	u, err := url.Parse(origin)
	base, berr := url.Parse(w.BaseURL)
	if err != nil || berr != nil || u.Path != "" || u.Host == "" || !strings.EqualFold(u.Scheme, base.Scheme) {
		return false
	}
	return strings.EqualFold(u.Host, base.Host) || strings.EqualFold(u.Host, host)
}
