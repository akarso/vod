// Command vod is the single VOD platform binary.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	catalogadmin "github.com/akarso/vod/internal/catalog/adapters/adminweb"
	catalogfiles "github.com/akarso/vod/internal/catalog/adapters/files"
	catalogpg "github.com/akarso/vod/internal/catalog/adapters/postgres"
	catalogweb "github.com/akarso/vod/internal/catalog/adapters/web"
	catalogapp "github.com/akarso/vod/internal/catalog/app"
	entitlementpg "github.com/akarso/vod/internal/entitlement/adapters/postgres"
	entitlementapp "github.com/akarso/vod/internal/entitlement/app"
	identitypg "github.com/akarso/vod/internal/identity/adapters/postgres"
	identityweb "github.com/akarso/vod/internal/identity/adapters/web"
	identityapp "github.com/akarso/vod/internal/identity/app"
	mediapg "github.com/akarso/vod/internal/media/adapters/postgres"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/doctor"
	"github.com/akarso/vod/internal/platform/eventbus"
	"github.com/akarso/vod/internal/platform/httpx"
	"github.com/akarso/vod/internal/platform/logx"
	"github.com/akarso/vod/internal/platform/theme"
	"github.com/akarso/vod/internal/platform/version"
	playbackpg "github.com/akarso/vod/internal/playback/adapters/postgres"
	playbackapp "github.com/akarso/vod/internal/playback/app"
	"github.com/go-chi/chi/v5"

	adminweb "github.com/akarso/vod/web/admin"
	"github.com/akarso/vod/web/vendor"
)

type env struct {
	ctx    context.Context
	cfg    config.Config
	args   []string
	stdout io.Writer
	stderr io.Writer
}

type command struct {
	needsDB bool
	run     func(env) error
}

func commands() map[string]command {
	return map[string]command{
		"version":               {run: func(e env) error { _, err := fmt.Fprintln(e.stdout, version.String()); return err }},
		"serve":                 {needsDB: true, run: runServe},
		"worker":                {needsDB: true, run: runWorker},
		"encoder":               {needsDB: true, run: runEncoder},
		"migrate":               {needsDB: true, run: runMigrate},
		"doctor":                {needsDB: true, run: runDoctor},
		"admin:create":          {needsDB: true, run: runAdminCreate},
		"media:import":          {needsDB: true, run: runMediaImport},
		"media:reencode":        {needsDB: true, run: runMediaReencode},
		"media:fix-permissions": {run: runMediaFixPermissions},
		"theme:check":           {run: runThemeCheck},
		"theme:fixtures":        {run: runThemeFixtures},
		"theme:preview":         {run: runThemePreview},
	}
}

func usage(w io.Writer, cmds map[string]command) {
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "usage: vod <command> [args]")
	for _, n := range names {
		fmt.Fprintln(w, "  "+n)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	cmds := commands()
	if len(args) == 0 {
		usage(stderr, cmds)
		return 2
	}
	cmd, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		usage(stderr, cmds)
		return 2
	}
	load := config.LoadBase
	if cmd.needsDB {
		load = config.Load
	}
	cfg, err := load(getenv("VOD_CONFIG"), getenv)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if err := cmd.run(env{ctx: ctx, cfg: cfg, args: args[1:], stdout: stdout, stderr: stderr}); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

func runMigrate(e env) error { return db.Migrate(e.ctx, e.cfg.DatabaseURL) }

func runWorker(e env) error {
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		return err
	}
	bus.SetShutdownTimeout(e.cfg.ShutdownTimeout)
	bus.SetLogger(logx.New(e.cfg.LogLevel))
	registerSubscriptions(bus)
	pctx, stopPurge := context.WithCancel(e.ctx)
	purged := make(chan struct{})
	go func() {
		defer close(purged)
		purgeIdentity(pctx, identityapp.NewService(identitypg.NewRepo(pool), nil, identityapp.Options{}), logx.New(e.cfg.LogLevel))
	}()
	err = bus.Run(e.ctx)
	stopPurge()
	<-purged // finish before the pool closes
	return err
}

// registerSubscriptions registers every module's event subscribers. serve and worker
// both call it: Publish enqueues one delivery per subscriber known to the publishing process.
func registerSubscriptions(bus *eventbus.Bus) {
	_ = bus // no subscribers yet (TitlePublished / TitleUnpublished have none in S4)
}

func runServe(e env) error {
	log := logx.New(e.cfg.LogLevel)
	// A theme with an incompatible contract must stop the app before anything is served.
	engine, static, err := loadEngine(e.cfg)
	if err != nil {
		return err
	}
	// Render every page in every locale now: a missing asset or a broken template must
	// stop the app at startup instead of returning 500 on live requests.
	if errs := theme.Check(engine); len(errs) > 0 {
		return errors.Join(errs...)
	}
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if e.cfg.LiveAssets {
		log.Warn("live_assets is enabled: static files are re-read and hashed on every page view; use only in development")
		engine.WithLiveAssets()
	}
	get := func() (*theme.Engine, error) { return engine, nil }
	storefront := theme.Handler(get, static, e.cfg.SiteName, log, false)
	catalogSvc := catalogapp.NewService(catalogpg.NewRepo(pool))
	if e.cfg.SMTPAddr == "" && !isLocalBaseURL(e.cfg.BaseURL) {
		// Without a relay sign-in links are written to the log: fine on localhost, a leak anywhere else.
		return errors.New("smtp_addr is required unless base_url is localhost (sign-in links would end up in the log); set VOD_SMTP_ADDR")
	}
	mailer, err := newMailer(e.cfg, log)
	if err != nil {
		return err
	}
	adminR, err := admin.New(adminweb.FS, theme.NewStatic(adminweb.FS, vendor.FS), e.cfg.DefaultLocale)
	if err != nil {
		return err
	}
	adminR.AddNav("nav.titles", "/admin/titles")
	if err := adminR.Check(catalogadmin.CheckFixtures()); err != nil {
		return err
	}
	bus, err := eventbus.New(pool, time.Now) // serve only publishes; the worker delivers
	if err != nil {
		return err
	}
	registerSubscriptions(bus)
	var images catalogapp.ImageStore
	if e.cfg.MediaDir != "" {
		store, err := catalogfiles.NewImageStore(e.cfg.MediaDir)
		if err != nil {
			return err
		}
		images = store
	}
	editor := catalogapp.NewEditor(catalogpg.NewAdminRepo(pool, bus, time.Now), images, engine.DefaultLocale(), engine.Locales(), time.Now)
	idMail := loginMailer{engine: get, mail: mailer, ttl: 15 * time.Minute, site: e.cfg.SiteName}
	idSvc := newIdentity(pool, e.cfg, idMail, log)
	defer func() { // stop new sign-in mails; give those in flight a few seconds (below Docker's 10s stop grace)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		idSvc.Close(ctx)
	}()
	idWeb := identityweb.New(identityweb.Deps{Svc: idSvc, Admin: adminR, AdminStatic: theme.NewStatic(adminweb.FS, vendor.FS), Engine: get,
		SiteName: e.cfg.SiteName, ViewerAccounts: e.cfg.ViewerAccounts, BaseURL: e.cfg.BaseURL, TrustedProxies: e.cfg.TrustedProxies, Log: log})
	med, err := newMedia(e.cfg, pool, bus, idWeb.SameOrigin, engine.Locales(), log)
	if err != nil {
		return err
	}
	access := entitlementapp.NewService(entitlementpg.New(pool), time.Now)
	play, err := newPlayback(e.cfg, pool, idWeb.SameOrigin, access, log)
	if err != nil {
		return err
	}
	if play != nil {
		idWeb.AdminJSONRoutes = play.Routes
	}
	catalogRoutes := catalogadmin.Routes(catalogadmin.Deps{Editor: editor, Admin: adminR, SameOrigin: idWeb.SameOrigin, Engine: get, SiteName: e.cfg.SiteName, Log: log,
		Recording: med.recording(e.cfg, adminR.Locale()), ViewerAccounts: e.cfg.ViewerAccounts})
	idWeb.AdminRoutes = func(r chi.Router) {
		catalogRoutes(r)
		if med.uploads != nil {
			med.uploads.Routes(r)
		}
		if med.recordings != nil {
			med.recordings.Routes(r)
		}
	}
	sweepCtx, stopSweep := context.WithCancel(e.ctx)
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		med.sweep(sweepCtx, log)
	}()
	defer func() { // before the pool closes
		stopSweep()
		<-swept
	}()
	var mountErr error
	router := httpx.NewRouter(httpx.Deps{Log: log, Pinger: pool, Mount: func(r chi.Router) {
		if err := idWeb.Mount(r); err != nil {
			mountErr = err
			return
		}
		mountErr = catalogweb.Mount(r, catalogweb.Deps{Svc: catalogSvc, Engine: get, SiteName: e.cfg.SiteName, MediaDir: e.cfg.MediaDir, Log: log,
			NotFound: theme.NotFoundHandler(get, e.cfg.SiteName, log, false)})
		mountWatch(r, e.cfg.ViewerAccounts, play, idWeb.RequireViewerJSON)
		r.Handle("/*", storefront)
	}})
	if mountErr != nil {
		return mountErr
	}
	if isLocalBaseURL(e.cfg.BaseURL) {
		log.Warn("base_url points at localhost: canonical, hreflang, Open Graph and sitemap URLs will be wrong in production; set VOD_BASE_URL", "base_url", e.cfg.BaseURL)
	}
	return httpx.Serve(e.ctx, e.cfg.HTTPAddr, router, log)
}

// isLocalBaseURL: base_url points at this machine (localhost or a loopback address), the
// only place where sign-in links written to the log are acceptable. A LAN or staging host
// is not: its logs may be shipped elsewhere, and a link in them signs anyone in.
func isLocalBaseURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

func runDoctor(e env) error {
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	// A connection failure is reported as a failed check, not an abort.
	var p doctor.Pinger = failPinger{err}
	ready := func(context.Context) ([]playbackapp.ReadyAsset, error) { return nil, errors.New("no database") }
	held := func(context.Context, time.Duration) ([]mediaapp.HeldDir, error) {
		return nil, errors.New("no database")
	}
	if err == nil {
		ready = playbackpg.NewRecordings(pool).ReadyAssets
		held = mediapg.NewRepo(pool, nil, time.Now).HeldStreamDirs // reads only: no events
		defer pool.Close()
		p = pool
	}
	checks := doctor.Run(e.ctx, e.cfg, p)
	checks = append(checks, themeCheck(e.cfg), smtpCheck(e.cfg), encoderCheck(e.ctx, e.cfg))
	checks = append(checks, streamChecks(e.ctx, e.cfg, ready, http.DefaultClient)...)
	if e.cfg.StorageDir != "" {
		checks = append(checks, heldCheck(e.ctx, e.cfg, held))
	}
	// Informational: compare with docker stop_grace_period / systemd TimeoutStopSec.
	if e.cfg.LiveAssets {
		checks = append(checks, doctor.Check{Name: "live_assets", OK: true, Detail: "info: enabled (development only; costs a file read and hash per asset per page view)"})
	}
	if isLocalBaseURL(e.cfg.BaseURL) {
		checks = append(checks, doctor.Check{Name: "base_url", OK: true, Detail: "info: " + e.cfg.BaseURL + " is a local address; set VOD_BASE_URL before going public (canonical, hreflang, OG, sitemap)"})
	}
	checks = append(checks, doctor.Check{Name: "worker_stop", OK: true, Detail: fmt.Sprintf("info: worst-case stop %s; keep stop_grace_period / TimeoutStopSec above it", eventbus.WorstCaseStop(e.cfg.ShutdownTimeout))})
	for _, c := range checks {
		status := "OK  "
		if !c.OK {
			status = "FAIL"
		}
		fmt.Fprintf(e.stdout, "%s %s: %s\n", status, c.Name, c.Detail)
	}
	if !doctor.AllOK(checks) {
		return errors.New("doctor: some checks failed")
	}
	return nil
}

type failPinger struct{ err error }

func (f failPinger) Ping(context.Context) error { return f.err }

func themeCheck(cfg config.Config) doctor.Check {
	engine, _, err := loadEngine(cfg)
	if err != nil {
		return doctor.Check{Name: "theme", Detail: err.Error()}
	}
	if errs := theme.Check(engine); len(errs) > 0 {
		return doctor.Check{Name: "theme", Detail: errors.Join(errs...).Error()}
	}
	return doctor.Check{Name: "theme", OK: true, Detail: fmt.Sprintf("%s (contract %d)", engine.Manifest().Name, theme.ContractVersion)}
}
