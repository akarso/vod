//go:build e2e

// Package e2e drives the real binary with a real browser (chromedp) and runs axe-core.
// Run: go test -tags e2e ./e2e/   (needs Docker for PostgreSQL and a Chrome/Chromium).
package e2e

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/notification/adapters/smtp/smtptest"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

//go:embed vendor/axe.min.js
var axeJS string

type app struct {
	base string
	bin  string
	env  []string
	smtp *smtptest.Server
	db   *pgxpool.Pool // the app's database, for tests that set state directly
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func writePNG(t *testing.T, path string, c color.Color) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1600, 900)) // landscape, like the first picture of a real title
	for x := 0; x < 1600; x++ {
		for y := 0; y < 900; y++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func start(t *testing.T) app { return startWith(t, nil) }

// startWith starts the app with extra environment; the app always gets a test SMTP relay.
// e2eStreamSecret signs stream links in every e2e run (nginx gets the same one).
var e2eStreamSecret = strings.Repeat("e", 43)

func startWith(t *testing.T, extra []string) app {
	t.Helper()
	smtpSrv := smtptest.Start(t)
	pool := testdb.New(t)
	dbURL := pool.Config().ConnString()
	bin := filepath.Join(t.TempDir(), "vod")
	build := exec.Command("go", "build", "-o", bin, "./cmd/vod")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	media := t.TempDir()
	for i, n := range []string{"wesele", "lalka", "zemsta"} {
		writePNG(t, filepath.Join(media, n+".png"), color.RGBA{uint8(90 + i*50), 60, 80, 255})
	}
	addr := freeAddr(t)
	env := append(os.Environ(), "VOD_DATABASE_URL="+dbURL, "VOD_MEDIA_DIR="+media, "VOD_HTTP_ADDR="+addr, "VOD_BASE_URL=http://"+addr,
		"VOD_SMTP_ADDR="+smtpSrv.Addr(), "VOD_SMTP_TLS=none", "VOD_SMTP_FROM=VOD <no-reply@vod.test>",
		"VOD_STREAM_SECRET="+e2eStreamSecret) // serve refuses storage_dir without one
	env = append(env, extra...)
	imp := exec.Command(bin, "media:import", "testdata/seed.yaml")
	imp.Env = env
	if out, err := imp.CombinedOutput(); err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	srv := exec.Command(bin, "serve")
	srv.Env = env
	var logs bytes.Buffer
	srv.Stdout, srv.Stderr = &logs, &logs
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Signal(os.Interrupt); _ = srv.Wait() })
	for i := 0; i < 100; i++ {
		if resp, err := http.Get("http://" + addr + "/readyz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return app{base: "http://" + addr, bin: bin, env: env, smtp: smtpSrv, db: pool}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server did not become ready:\n%s", logs.String())
	return app{}
}

func browser(t *testing.T) context.Context {
	t.Helper()
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.Flag("no-sandbox", true), chromedp.Flag("disable-gpu", true),
		chromedp.Flag("autoplay-policy", "no-user-gesture-required")) // the preview starts playing after its fetches
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelC := chromedp.NewContext(actx)
	ctx, cancelT := context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(func() { cancelT(); cancelC(); cancelA() })
	return ctx
}

type axeResult struct {
	Violations []struct {
		ID     string                   `json:"id"`
		Impact string                   `json:"impact"`
		Help   string                   `json:"help"`
		Nodes  []struct{ Target []any } `json:"nodes"`
	} `json:"violations"`
}

func awaitPromise(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }

// axe injects axe-core into the current page and fails the test on any violation.
func axe(t *testing.T, ctx context.Context, where string) {
	t.Helper()
	var raw string
	err := chromedp.Run(ctx,
		chromedp.Evaluate(axeJS, nil),
		chromedp.Evaluate(`axe.run().then(r => JSON.stringify({violations: r.violations}))`, &raw, awaitPromise),
	)
	if err != nil {
		t.Fatalf("%s: axe: %v", where, err)
	}
	var res axeResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatal(err)
	}
	for _, v := range res.Violations {
		t.Errorf("%s: axe %s (%s): %s — %d node(s), first %v", where, v.ID, v.Impact, v.Help, len(v.Nodes), v.Nodes[0].Target)
	}
}

func TestViewerJourney(t *testing.T) {
	a := start(t)
	ctx := browser(t)

	cases := []struct {
		loc, prefix, heading, first, firstEN string
	}{
		{"pl", "", "Katalog", "Wesele", ""},
		{"en", "/en", "Catalogue", "The Wedding", ""},
	}
	for _, c := range cases {
		t.Run(c.loc, func(t *testing.T) {
			var featured int
			if err := chromedp.Run(ctx,
				chromedp.Navigate(a.base+c.prefix+"/"),
				chromedp.WaitVisible("h1"),
				chromedp.Evaluate(`document.querySelectorAll('.card').length`, &featured),
			); err != nil {
				t.Fatal(err)
			}
			if featured == 0 {
				t.Fatal("home page shows no title cards")
			}
			axe(t, ctx, c.loc+" home")

			var h1, lang string
			var cards int
			if err := chromedp.Run(ctx,
				chromedp.Navigate(a.base+c.prefix+"/catalog/"),
				chromedp.WaitVisible("h1"),
				chromedp.Text("h1", &h1),
				chromedp.AttributeValue("html", "lang", &lang, nil),
				chromedp.Evaluate(`document.querySelectorAll('.card').length`, &cards),
			); err != nil {
				t.Fatal(err)
			}
			if h1 != c.heading || lang != c.loc || cards != 3 {
				t.Fatalf("h1=%q lang=%q cards=%d", h1, lang, cards)
			}
			axe(t, ctx, c.loc+" catalog")

			// open the first title from the list
			var name string
			var imgOK bool
			if err := chromedp.Run(ctx,
				chromedp.Click(fmt.Sprintf(`.card a[href^="%s/catalog/"]`, c.prefix), chromedp.ByQuery),
				chromedp.WaitVisible(".title-page h1"),
				chromedp.Text(".title-page h1", &name),
				chromedp.Evaluate(`(() => { const i = document.querySelector('.gallery img'); return !!i && i.complete && i.naturalWidth > 0 })()`, &imgOK),
			); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains("Wesele The Wedding Lalka The Doll Zemsta", name) {
				t.Fatalf("title h1 = %q", name)
			}
			_ = imgOK
			axe(t, ctx, c.loc+" title")
		})
	}
}

func TestTitlePageDetails(t *testing.T) {
	a := start(t)
	ctx := browser(t)
	var h1, canonical, ogImage string
	var imgOK, hasCredits bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/en/catalog/wesele"),
		chromedp.WaitVisible(".title-page h1"),
		chromedp.Text(".title-page h1", &h1),
		chromedp.Evaluate(`document.querySelector('link[rel=canonical]').href`, &canonical),
		chromedp.Evaluate(`document.querySelector('meta[property="og:image"]').content`, &ogImage),
		chromedp.Evaluate(`(() => { const i = document.querySelector('.gallery img'); return !!i && i.complete && i.naturalWidth > 0 })()`, &imgOK),
		chromedp.Evaluate(`document.querySelector('.credits').textContent.includes('Director')`, &hasCredits),
	); err != nil {
		t.Fatal(err)
	}
	if h1 != "The Wedding" || canonical != a.base+"/en/catalog/wesele" || ogImage != a.base+"/media/wesele.png" || !imgOK || !hasCredits {
		t.Fatalf("h1=%q canonical=%q og=%q img=%v credits=%v", h1, canonical, ogImage, imgOK, hasCredits)
	}
	axe(t, ctx, "title details")
}

func TestUnknownTitleShowsAccessible404(t *testing.T) {
	a := start(t)
	ctx := browser(t)
	if err := chromedp.Run(ctx, chromedp.Navigate(a.base+"/catalog/nie-ma"), chromedp.WaitVisible("h1")); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "404")
}

// TestPoloniaTheme runs the storefront with the client theme: accessible pages, its own
// fonts loaded from this server, nothing fetched from other hosts.
func TestPoloniaTheme(t *testing.T) {
	dir, err := filepath.Abs("../themes/polonia")
	if err != nil {
		t.Fatal(err)
	}
	a := startWith(t, []string{"VOD_THEME_DIR=" + dir, "VOD_SITE_NAME=Teatr Polonia"})
	ctx := browser(t)
	for _, c := range []struct{ prefix, featured string }{{"", "Lalka"}, {"/en", "The Doll"}} {
		for _, page := range []string{"/", "/catalog/", "/catalog/wesele"} {
			where := c.prefix + page
			var h1, font string
			var external int
			var fontOK bool
			if err := chromedp.Run(ctx,
				chromedp.Navigate(a.base+c.prefix+page),
				chromedp.WaitVisible("h1"),
				chromedp.Text("h1", &h1),
				chromedp.Evaluate(`getComputedStyle(document.querySelector('h1')).fontFamily`, &font),
				chromedp.Evaluate(`document.fonts.ready.then(() => document.fonts.check('700 1em "PT Serif"'))`, &fontOK, awaitPromise),
				chromedp.Evaluate(`performance.getEntriesByType('resource').filter(r => !r.name.startsWith(location.origin)).length`, &external),
			); err != nil {
				t.Fatalf("%s: %v", where, err)
			}
			if !strings.Contains(font, "PT Serif") || !fontOK {
				t.Errorf("%s: h1 font %q loaded=%v", where, font, fontOK)
			}
			if external != 0 {
				t.Errorf("%s: %d resources from other hosts", where, external)
			}
			if page == "/" && h1 != c.featured {
				t.Errorf("%s: hero h1 = %q, want %q", where, h1, c.featured)
			}
			axe(t, ctx, "polonia "+where)
		}
	}
}

func mediaDir(t *testing.T, a app) string {
	t.Helper()
	for _, kv := range a.env {
		if v, ok := strings.CutPrefix(kv, "VOD_MEDIA_DIR="); ok {
			return v
		}
	}
	t.Fatal("no VOD_MEDIA_DIR")
	return ""
}

func startPolonia(t *testing.T) app {
	t.Helper()
	dir, err := filepath.Abs("../themes/polonia")
	if err != nil {
		t.Fatal(err)
	}
	return startWith(t, []string{"VOD_THEME_DIR=" + dir, "VOD_SITE_NAME=Teatr Polonia"})
}

// On a short screen (phone held sideways, browser bars shown) the hero grows with its text instead of cutting off the top.
func TestPoloniaHeroNotClippedOnShortScreen(t *testing.T) {
	a := startPolonia(t)
	ctx := browser(t)
	var ok bool
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(800, 250),
		chromedp.Navigate(a.base+"/"),
		chromedp.WaitVisible(".hero-title"),
		chromedp.Evaluate(`(() => { const h = document.querySelector('.hero'), k = document.querySelector('.hero .kicker');
			return k.getBoundingClientRect().top >= h.getBoundingClientRect().top && h.scrollHeight <= h.clientHeight + 1 })()`, &ok),
	); err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("hero text is clipped at 800x250")
	}
}

// White text over a white photo stays readable: the backdrop next to every line of hero
// text (home page and title page) is dark enough for WCAG AA (4.5:1 against #fff).
func TestPoloniaHeroTextReadableOverBrightPhoto(t *testing.T) {
	a := startPolonia(t)
	writePNG(t, filepath.Join(mediaDir(t, a), "lalka.png"), color.White) // the featured title
	ctx := browser(t)
	lin := func(c uint32) float64 {
		v := float64(c>>8) / 255
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	for page, sel := range map[string]string{"/": ".hero .kicker, .hero-title, .hero-teaser", "/catalog/lalka": ".title-hero .back, .title-hero h1, .title-hero .meta"} {
		var shot []byte
		var points [][2]float64
		if err := chromedp.Run(ctx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Navigate(a.base+page),
			chromedp.WaitVisible("h1"),
			chromedp.Evaluate(`document.querySelector('.hero-img').decode().then(() =>
				[...document.querySelectorAll('`+sel+`')].flatMap(e => {
					const r = e.getBoundingClientRect();
					return [[r.left - 6, r.top + 2], [r.left - 6, r.top + r.height / 2], [r.left - 6, r.bottom - 2]];
				}))`, &points, awaitPromise),
			chromedp.CaptureScreenshot(&shot),
		); err != nil {
			t.Fatalf("%s: %v", page, err)
		}
		if len(points) < 9 {
			t.Fatalf("%s: found %d sample points", page, len(points))
		}
		img, err := png.Decode(bytes.NewReader(shot))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range points {
			r, g, b, _ := img.At(int(p[0]), int(p[1])).RGBA()
			l := 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
			if ratio := 1.05 / (l + 0.05); ratio < 4.5 {
				t.Errorf("%s: backdrop at %v: contrast with white %.2f:1, want >= 4.5", page, p, ratio)
			}
		}
	}
}
