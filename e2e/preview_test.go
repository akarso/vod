//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/akarso/vod/internal/platform/testnginx"
)

type previewEnv struct {
	a       app
	browser context.Context // signed in once: the app limits sign-ins per address
	nginx   string          // base URL of nginx in front of serve
	logs    func() string
	title   string
	asset   string
	storage string
	srv     *testnginx.Server
}

// runEncoder runs the encoder until done reports true.
func runEncoder(t *testing.T, a app, what string, done func() bool) {
	t.Helper()
	enc := exec.Command(a.bin, "encoder")
	enc.Env = a.env
	var encLog strings.Builder
	enc.Stdout, enc.Stderr = &encLog, &encLog
	if err := enc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = enc.Process.Signal(os.Interrupt); _ = enc.Wait() }()
	deadline := time.Now().Add(3 * time.Minute)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not done:\n%s", what, encLog.String())
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// streamFiles reads encoded/<asset>/<dir> as nginx's files.
func streamFiles(t *testing.T, storage, asset, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	if err := filepath.WalkDir(filepath.Join(storage, "encoded", asset, dir), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(storage, p)
		files["/srv/vod/storage/"+filepath.ToSlash(rel)] = b
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// currentDir is the recording's current stream directory.
func currentDir(t *testing.T, a app, asset string) string {
	t.Helper()
	var dir string
	err := a.db.QueryRow(context.Background(), `SELECT dir FROM asset_stream_dirs WHERE asset_id = $1 AND state = 'current'`, asset).Scan(&dir)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return dir
}

// setupPreview encodes a 30 s clip with the real encoder (ffmpeg + packager,
// as in TestEncoderIntegration_*) for a seeded title, and puts nginx with
// the stream files and the repository's config in front of serve.
func setupPreview(t *testing.T) previewEnv {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "packager"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not in PATH")
		}
	}
	storage := t.TempDir()
	a := startWith(t, []string{"VOD_STORAGE_DIR=" + storage, "VOD_UPLOAD_RESERVE_GB=0", "VOD_STREAM_TTL=6s", "VOD_ENCODE_PRESET=veryfast"})
	ctx := context.Background()
	var title string
	if err := a.db.QueryRow(ctx, `SELECT id FROM titles WHERE slug = 'wesele'`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	up := uuid.NewString()
	key := "originals/" + up + ".mp4"
	clip := filepath.Join(storage, key)
	out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi", "-i", "sine",
		"-t", "30", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", clip).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	info, err := os.Stat(clip)
	if err != nil {
		t.Fatal(err)
	}
	asset := uuid.NewString()
	if _, err := a.db.Exec(ctx, `INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id)
		VALUES ($1, $2, 'uploaded', $3, 'clip.mp4', $4, $5)`, asset, title, key, info.Size(), up); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(ctx, `INSERT INTO encoding_jobs (id, asset_id, state, created_at) VALUES ($1, $2, 'queued', now())`, uuid.NewString(), asset); err != nil {
		t.Fatal(err)
	}
	runEncoder(t, a, "first encoding", func() bool {
		var state string
		if err := a.db.QueryRow(ctx, `SELECT state FROM assets WHERE id = $1`, asset).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state == "ready"
	})
	files := streamFiles(t, storage, asset, currentDir(t, a, asset))
	target, _ := url.Parse(a.base)
	srv := testnginx.Run(t, testnginx.Options{Upstream: httputil.NewSingleHostReverseProxy(target), Secret: e2eStreamSecret, Files: files})
	// Same host as serve (cookies are per host, not per port): signing in on serve signs in through nginx too.
	base := strings.Replace(srv.Base, "localhost", "127.0.0.1", 1)
	bctx := browser(t)
	signInAdmin(t, a, bctx, "editor@example.pl", 1)
	return previewEnv{a: a, browser: bctx, nginx: base, logs: srv.Logs, title: title, asset: asset, storage: storage, srv: srv}
}

// openTitle opens the title page through nginx in a new tab of the signed-in browser.
func (p previewEnv) openTitle(t *testing.T, before ...chromedp.Action) context.Context {
	t.Helper()
	ctx, cancel := chromedp.NewContext(p.browser)
	t.Cleanup(cancel)
	actions := append(before, chromedp.Navigate(p.nginx+"/admin/titles/"+p.title), chromedp.WaitVisible(`.preview-open`))
	if err := chromedp.Run(ctx, actions...); err != nil {
		t.Fatal(err)
	}
	return ctx
}

var renewPattern = []*fetch.RequestPattern{{URLPattern: "*/admin/stream-sessions/*/renew"}}

// countRenewals answers the paused renewal requests (enable fetch with
// renewPattern): decide returns "fail" (connection failed), "hang" (never
// answered), "401", or "" (sent on). It returns how many were sent on.
func countRenewals(ctx context.Context, decide func(*fetch.EventRequestPaused) string) func() int {
	var mu sync.Mutex
	sent := 0
	chromedp.ListenTarget(ctx, func(ev any) {
		e, ok := ev.(*fetch.EventRequestPaused)
		if !ok {
			return
		}
		what := ""
		if decide != nil {
			what = decide(e)
		}
		go func() {
			c := cdp.WithExecutor(ctx, chromedp.FromContext(ctx).Target)
			switch what {
			case "hang":
			case "fail":
				_ = fetch.FailRequest(e.RequestID, network.ErrorReasonConnectionFailed).Do(c)
			case "401":
				_ = fetch.FulfillRequest(e.RequestID, 401).WithResponseHeaders([]*fetch.HeaderEntry{{Name: "Content-Type", Value: "application/json"}}).
					WithBody(base64.StdEncoding.EncodeToString([]byte(`{"error":"auth"}`))).Do(c)
			default:
				mu.Lock()
				sent++
				mu.Unlock()
				_ = fetch.ContinueRequest(e.RequestID).Do(c)
			}
		}()
	})
	return func() int { mu.Lock(); defer mu.Unlock(); return sent }
}

const awaitPlaying = `new Promise((res, rej) => {
  const v = document.querySelector('.preview-video');
  if (v.currentTime > 0 && !v.paused) return res(true);
  v.addEventListener('playing', () => res(true), { once: true });
  setTimeout(() => rej(new Error('no playing event in 15 s; message: ' + document.querySelector('.preview-msg').textContent)), 15000);
})`

func TestPreview(t *testing.T) {
	p := setupPreview(t)

	t.Run("Plays", func(t *testing.T) {
		ctx := p.openTitle(t)
		var mu sync.Mutex
		var foreign []string
		seen := 0
		chromedp.ListenTarget(ctx, func(ev any) {
			if e, ok := ev.(*network.EventRequestWillBeSent); ok {
				mu.Lock()
				seen++
				mu.Unlock()
				u := e.Request.URL
				if !strings.HasPrefix(u, p.nginx+"/") && !strings.HasPrefix(u, "data:") && !strings.HasPrefix(u, "blob:") {
					mu.Lock()
					foreign = append(foreign, u)
					mu.Unlock()
				}
			}
		})
		var ok bool
		if err := chromedp.Run(ctx,
			network.Enable(),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			chromedp.Sleep(time.Second), // the controls render their text (and fonts)
		); err != nil || !ok {
			t.Fatalf("preview did not play: %v", err)
		}
		axe(t, ctx, "admin preview playing")
		// nothing leaves the site (Shaka's CSS names a Google font)
		mu.Lock()
		defer mu.Unlock()
		if seen == 0 {
			t.Fatal("no requests seen: the listener is not working")
		}
		// headless may not paint the hidden controls (and so not fetch the font):
		// no element of the player, pseudo-elements included, may ask for Roboto;
		// with the mouse on a control, so the tooltip rules (:hover) apply too
		var roboto []string
		if err := chromedp.Run(ctx,
			chromedp.ScrollIntoView(`.preview-box`),
			chromedp.MouseClickXY(0, 0, chromedp.ButtonNone), // move the mouse away first
			chromedp.ActionFunc(func(c context.Context) error {
				var box []float64
				if err := chromedp.Evaluate(`(() => { const b = document.querySelector('.shaka-tooltips-on button').getBoundingClientRect(); return [b.x + b.width/2, b.y + b.height/2]; })()`, &box).Do(c); err != nil {
					return err
				}
				return input.DispatchMouseEvent(input.MouseMoved, box[0], box[1]).Do(c)
			}),
			chromedp.Sleep(300*time.Millisecond),
			chromedp.ActionFunc(func(c context.Context) error {
				var hovered bool
				if err := chromedp.Evaluate(`(() => { const b = document.querySelector('.shaka-tooltips-on button'); return b.matches(':hover') && getComputedStyle(b, '::after').content !== 'none'; })()`, &hovered).Do(c); err != nil {
					return err
				}
				if !hovered {
					return errors.New("the mouse is not on a tooltip button: the sweep would miss the :hover rules")
				}
				return nil
			}),
			chromedp.Evaluate(`(() => {
		  const box = document.querySelector('.preview-box'), out = [];
		  for (const el of [box, ...box.querySelectorAll('*')])
		    for (const pseudo of [null, '::before', '::after'])
		      if (getComputedStyle(el, pseudo).fontFamily.includes('Roboto')) out.push(el.className + (pseudo || ''));
		  return out.slice(0, 5);
		})()`, &roboto)); err != nil {
			t.Fatal(err)
		}
		if len(roboto) > 0 {
			t.Errorf("player elements use Roboto (fetched from Google when painted): %v", roboto)
		}
		if len(foreign) > 0 {
			t.Fatalf("requests to other origins: %v", foreign)
		}
	})

	// The editor closes the preview and opens it again at once, several times:
	// the old player's teardown must not strip the new one's source.
	t.Run("CloseAndReopen", func(t *testing.T) {
		ctx := p.openTitle(t)
		var ok bool
		if err := chromedp.Run(ctx,
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
		); err != nil {
			t.Fatal(err)
		}
		// a slow teardown (a busy page): the old player lets go of the <video> late
		slow := `(() => { const d = shaka.ui.Overlay.prototype.destroy;
			shaka.ui.Overlay.prototype.destroy = async function (...a) { await new Promise((r) => setTimeout(r, 700)); return d.apply(this, a); };
			return true; })()`
		if err := chromedp.Run(ctx, chromedp.Evaluate(slow, &ok), chromedp.Sleep(1500*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		for i := range 4 {
			// close (twice, as two critical errors in a row do) and reopen in one
			// task, so the new start races the teardown
			if err := chromedp.Run(ctx,
				// the old player plays on until stopped: mark it, then wait for the new one
				chromedp.Evaluate(`window.vodOld = document.querySelector('.preview-video').currentTime; { const c = document.querySelector('.preview-close'); c.click(); c.click(); document.querySelector('.preview-open').click(); } true`, &ok),
				// the new opening starts from the beginning and keeps playing
				chromedp.Poll(`(() => { const v = document.querySelector('.preview-video'); return !!v.currentSrc && v.currentTime > 0.3 && v.currentTime < window.vodOld && !v.paused; })()`, nil, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(time.Second),
				chromedp.Poll(`(() => { const v = document.querySelector('.preview-video'); return !!v.currentSrc && !v.paused && v.readyState >= 3 && document.querySelector('.preview-msg').hidden; })()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			); err != nil {
				var msg, state string
				_ = chromedp.Run(ctx, chromedp.Text(`.preview-msg`, &msg, chromedp.ByQuery),
					chromedp.Evaluate(`(() => { const v = document.querySelector('.preview-video'); return JSON.stringify({src: v.src, t: v.currentTime, paused: v.paused, rs: v.readyState, err: v.error && v.error.code, box: document.querySelector('.preview-player').hidden, open: document.querySelector('.preview-open').hidden}); })()`, &state))
				t.Fatalf("reopen %d: %v (message %q, state %s)", i+1, err, msg, state)
			}
		}
	})

	// Default clock, TTL 6 s: links are renewed at half their lifetime, so
	// nginx never sees an expired one.
	t.Run("EarlyRenewal", func(t *testing.T) {
		ctx := p.openTitle(t)
		renewals := countRenewals(ctx, nil)
		before := p.logs()
		var ok bool
		var at float64
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns(renewPattern),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			chromedp.Sleep(9*time.Second),
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime = 22; true`, &ok),
			chromedp.Poll(`document.querySelector('.preview-video').currentTime > 22.5`, nil, chromedp.WithPollingTimeout(10*time.Second)),
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime`, &at),
		); err != nil {
			t.Fatalf("playback with early renewals: %v", err)
		}
		if n := renewals(); n < 1 { // renewal rides on requests, which come in bursts
			t.Fatalf("no renewal in 9 s with a 6 s link")
		}
		if strings.Contains(strings.TrimPrefix(p.logs(), before), "] 410 sid=") {
			t.Fatalf("an expired link reached nginx despite early renewal:\n%s", p.logs())
		}
	})

	// The early renewal hangs (serve unreachable): requests keep going with
	// the link that still works instead of waiting for it.
	t.Run("EarlyRenewalDoesNotBlock", func(t *testing.T) {
		ctx := p.openTitle(t)
		countRenewals(ctx, func(*fetch.EventRequestPaused) string { return "hang" })
		var ok bool
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns(renewPattern),
			// a settable clock: the link's age is what the test says, however slow the machine
			chromedp.Evaluate(`window.vodAge = 0; window.vodStreamClock = {mono: () => window.vodAge, wall: () => window.vodAge}; true`, &ok),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			// past half the lifetime (6 s link), below "nearly expired": renewal in the background
			chromedp.Evaluate(`window.vodAge = 3500; document.querySelector('.preview-video').currentTime = 20; true`, &ok),
			chromedp.Poll(`document.querySelector('.preview-video').currentTime > 20.5`, nil, chromedp.WithPollingTimeout(3*time.Second)),
		); err != nil {
			t.Fatalf("stream requests waited for a hanging renewal: %v", err)
		}
	})

	// The early renewal is refused (signed out): the player stops with the message.
	t.Run("EarlyRenewalRefused", func(t *testing.T) {
		ctx := p.openTitle(t)
		countRenewals(ctx, func(*fetch.EventRequestPaused) string { return "401" })
		var ok bool
		var text string
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns(renewPattern),
			// a settable clock: the link's age is what the test says, however slow the machine
			chromedp.Evaluate(`window.vodAge = 0; window.vodStreamClock = {mono: () => window.vodAge, wall: () => window.vodAge}; true`, &ok),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			chromedp.Evaluate(`window.vodAge = 3500; document.querySelector('.preview-video').currentTime = 20; true`, &ok),
			chromedp.WaitVisible(`.preview-msg`),
			chromedp.Text(`.preview-msg`, &text, chromedp.ByQuery),
		); err != nil {
			t.Fatalf("refused renewal: %v", err)
		}
		if !strings.Contains(text, "Sesja panelu wygasła") {
			t.Fatalf("message = %q", text)
		}
	})

	// A link past 90% of its lifetime waits for its renewal; when the whole
	// retry round fails, the preview stops with one message, not a second round.
	t.Run("ExpiringRenewalFailsOnce", func(t *testing.T) {
		ctx := p.openTitle(t)
		var mu sync.Mutex
		failed := 0
		countRenewals(ctx, func(*fetch.EventRequestPaused) string { mu.Lock(); failed++; mu.Unlock(); return "fail" })
		var ok bool
		var text string
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns(renewPattern),
			chromedp.Evaluate(`window.vodAge = 0; window.vodStreamClock = {mono: () => window.vodAge, wall: () => window.vodAge}; true`, &ok),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			chromedp.Evaluate(`window.vodAge = 5500; document.querySelector('.preview-video').currentTime = 20; true`, &ok),
			chromedp.WaitVisible(`.preview-msg`),
			chromedp.Text(`.preview-msg`, &text, chromedp.ByQuery),
			chromedp.Sleep(3*time.Second), // a second round would show here
		); err != nil {
			t.Fatalf("failing renewal: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if failed != 4 {
			t.Errorf("renewal attempts = %d, want 4 (one try and three retries)", failed)
		}
		if !strings.Contains(text, "połączeni") {
			t.Errorf("message = %q", text)
		}
	})

	// Safari before 16 has no AbortSignal.timeout: the preview still starts.
	t.Run("WithoutAbortSignalTimeout", func(t *testing.T) {
		ctx := p.openTitle(t)
		var ok bool
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`delete AbortSignal.timeout; !AbortSignal.timeout`, &ok),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
		); err != nil || !ok {
			t.Fatalf("preview did not play: %v", err)
		}
	})

	t.Run("RecoversFrom410", func(t *testing.T) {
		// A frozen clock: the early renewal never happens, so links expire (TTL 6 s) mid-play.
		ctx := p.openTitle(t)
		var ok bool
		var at float64
		var msgHidden bool
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`window.vodStreamClock = {mono: () => 0, wall: () => 0}; true`, &ok),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			chromedp.Sleep(8*time.Second),
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime = 20; true`, &ok),
			chromedp.Poll(`document.querySelector('.preview-video').currentTime > 20.5`, nil, chromedp.WithPollingTimeout(20*time.Second)),
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime`, &at),
			chromedp.Evaluate(`document.querySelector('.preview-msg').hidden`, &msgHidden),
		); err != nil {
			t.Fatalf("playback after the link expired: %v\nnginx:\n%s", err, p.logs())
		}
		if at <= 20 || !msgHidden {
			t.Fatalf("currentTime %v, message hidden %v", at, msgHidden)
		}
		// nginx refused an expired link (410) and served the renewed one for the same session.
		line := regexp.MustCompile(`\] (\d{3}) sid=([A-Za-z0-9_-]{22}) `)
		gone := map[string]bool{}
		recovered := false
		for _, l := range strings.Split(p.logs(), "\n") {
			m := line.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			if m[1] == "410" {
				gone[m[2]] = true
			} else if m[1] == "200" && gone[m[2]] {
				recovered = true
			}
		}
		if !recovered {
			t.Fatalf("no 410 followed by a 200 for the same session:\n%s", p.logs())
		}
	})

	t.Run("RenewalRetriesAfterNetworkError", func(t *testing.T) {
		// Frozen clock again; the first renewal fails as if serve were restarting.
		// The player retries it and keeps playing, and every 410 of one moment
		// waits for the same renewal.
		ctx := p.openTitle(t)
		before := p.logs()
		var mu sync.Mutex
		failed, renewed := 0, 0
		chromedp.ListenTarget(ctx, func(ev any) {
			e, ok := ev.(*fetch.EventRequestPaused)
			if !ok {
				return
			}
			go func() {
				mu.Lock()
				fail := failed == 0
				if fail {
					failed++
				} else {
					renewed++
				}
				mu.Unlock()
				c := cdp.WithExecutor(ctx, chromedp.FromContext(ctx).Target)
				if fail {
					_ = fetch.FailRequest(e.RequestID, network.ErrorReasonConnectionFailed).Do(c)
				} else {
					_ = fetch.ContinueRequest(e.RequestID).Do(c)
				}
			}()
		})
		var ok, msgHidden bool
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns([]*fetch.RequestPattern{{URLPattern: "*/admin/stream-sessions/*/renew"}}),
			chromedp.Evaluate(`window.vodStreamClock = {mono: () => 0, wall: () => 0}; true`, &ok),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
			chromedp.Sleep(8*time.Second),
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime = 20; true`, &ok),
			chromedp.Poll(`document.querySelector('.preview-video').currentTime > 20.5`, nil, chromedp.WithPollingTimeout(25*time.Second)),
			chromedp.Evaluate(`document.querySelector('.preview-msg').hidden`, &msgHidden),
		); err != nil {
			var msg string
			_ = chromedp.Run(ctx, chromedp.Text(`.preview-msg`, &msg, chromedp.ByQuery))
			t.Fatalf("playback after a failed renewal: %v (message %q)", err, msg)
		}
		if !msgHidden {
			t.Fatal("error message shown")
		}
		// each moment links expire (one second of nginx's log) needs one renewal
		gone := 0
		moments := map[string]bool{}
		for _, l := range strings.Split(strings.TrimPrefix(p.logs(), before), "\n") {
			if strings.Contains(l, "] 410 sid=") {
				gone++
				moments[l[strings.Index(l, "[")+1:strings.Index(l, "]")]] = true
			}
		}
		mu.Lock()
		defer mu.Unlock()
		t.Logf("410s %d in %d moments, failed renewals %d, renewals %d", gone, len(moments), failed, renewed)
		if failed != 1 || renewed == 0 || renewed > len(moments) || gone < 2 {
			t.Fatalf("410s %d in %d moments, failed %d, renewals %d: want one failure and one renewal per moment", gone, len(moments), failed, renewed)
		}
	})

	t.Run("RewriteKeepsForeignURLs", func(t *testing.T) {
		ctx := p.openTitle(t)
		var foreign, own string
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`window.vodStream.rewrite('https://cdn.example/stream/1/a/b/c/stream/x.m4s', '/stream/9/s/i/a/stream/', location.origin)`, &foreign),
			chromedp.Evaluate(`window.vodStream.rewrite(location.origin + '/stream/1/a/b/c/stream/v/x.m4s', '/stream/9/s/i/a/stream/', location.origin)`, &own),
		); err != nil {
			t.Fatal(err)
		}
		if foreign != "https://cdn.example/stream/1/a/b/c/stream/x.m4s" {
			t.Errorf("foreign URL rewritten: %q", foreign)
		}
		if !strings.HasSuffix(own, "/stream/9/s/i/a/stream/v/x.m4s") || !strings.HasPrefix(own, p.nginx) {
			t.Errorf("own URL = %q", own)
		}
	})

	t.Run("UnsupportedWithoutMSE", func(t *testing.T) {
		noMSE := chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(`delete window.MediaSource; delete window.ManagedMediaSource;`).Do(ctx)
			return err
		})
		ctx := p.openTitle(t, noMSE)
		var text string
		if err := chromedp.Run(ctx,
			chromedp.Click(`.preview-open`),
			chromedp.WaitVisible(`.preview-msg`),
			chromedp.Text(`.preview-msg`, &text, chromedp.ByQuery),
		); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "Ta przeglądarka nie odtworzy podglądu") {
			t.Fatalf("message = %q", text)
		}
	})

	// Subtitles added while the preview plays: the repack publishes
	// stream-2 next to stream-1. The open preview plays on from stream-1
	// through renewals; nginx never answers it 403, 404 or 5xx. A new
	// opening plays stream-2.
	t.Run("KeepsPlayingThroughRepack", func(t *testing.T) {
		if d := currentDir(t, p.a, p.asset); d != "stream-1" {
			t.Fatalf("current dir before = %q", d)
		}
		ctx := p.openTitle(t)
		renewals := countRenewals(ctx, nil)
		before := len(p.logs())
		var ok bool
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns(renewPattern),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
		); err != nil {
			t.Fatal(err)
		}
		sid := newestSession(t, p.a)

		vtt := filepath.Join(t.TempDir(), "pl.vtt")
		if err := os.WriteFile(vtt, []byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nZażółć gęślą jaźń\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		editor := p.openTitle(t)
		if err := chromedp.Run(editor,
			chromedp.SetUploadFiles(`#sub-file-`+p.asset, []string{vtt}, chromedp.ByQuery),
			chromedp.Submit(`#sub-file-`+p.asset, chromedp.ByQuery),
			// the flash of a change viewers get (the page is a new document)
			chromedp.WaitVisible(`//*[contains(text(), 'Strumień zaktualizuje się za chwilę')]`, chromedp.BySearch),
		); err != nil {
			t.Fatalf("subtitle upload: %v", err)
		}
		runEncoder(t, p.a, "repack", func() bool { return currentDir(t, p.a, p.asset) == "stream-2" })
		p.srv.Copy(streamFiles(t, p.storage, p.asset, "stream-2"))

		// back to the start: every segment is fetched again, with links renewed for stream-1
		n0 := renewals()
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime = 1; true`, &ok),
			chromedp.Sleep(9*time.Second),
			chromedp.Poll(`(() => { const v = document.querySelector('.preview-video'); return v.currentTime > 5 && !v.paused; })()`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		); err != nil {
			t.Fatalf("the open preview stopped after the repack: %v", err)
		}
		if renewals() <= n0 {
			t.Fatal("no renewal after the repack")
		}
		lines := sessionLines(p.logs()[before:], sid)
		if len(lines) == 0 {
			t.Fatal("no stream requests of the open preview in nginx's log")
		}
		for _, l := range lines {
			if l.dir != "stream-1" || (l.status != "200" && l.status != "410") {
				t.Errorf("open preview: %s %s", l.status, l.dir)
			}
		}

		again := p.openTitle(t)
		if err := chromedp.Run(again, chromedp.Click(`.preview-open`), chromedp.Evaluate(awaitPlaying, &ok, awaitPromise)); err != nil {
			t.Fatalf("new preview: %v", err)
		}
		sid2 := newestSession(t, p.a)
		lines = sessionLines(p.logs()[before:], sid2)
		if len(lines) == 0 || lines[0].dir != "stream-2" || lines[0].status != "200" {
			t.Fatalf("new preview's requests: %+v", lines)
		}
	})

	// A new recording replaces the watched one (a re-encode: the same
	// replacement as a new upload). The open preview plays on from the old
	// recording and directory through renewals, its files stay on disk, and
	// nginx never answers it 403, 404 or 5xx. A new opening plays the new one.
	t.Run("KeepsPlayingThroughReplacement", func(t *testing.T) {
		t.Skip("PR 2b: B6 lifts this (grace period)")
		old, oldDir := playingAsset(t, p.a, p.title), currentDir(t, p.a, p.asset)
		ctx := p.openTitle(t)
		renewals := countRenewals(ctx, nil)
		before := len(p.logs())
		var ok bool
		if err := chromedp.Run(ctx,
			fetch.Enable().WithPatterns(renewPattern),
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
		); err != nil {
			t.Fatal(err)
		}
		sid := newestSession(t, p.a)

		re := exec.Command(p.a.bin, "media:reencode", "wesele")
		re.Env = p.a.env
		if out, err := re.CombinedOutput(); err != nil {
			t.Fatalf("media:reencode: %v\n%s", err, out)
		}
		runEncoder(t, p.a, "re-encode", func() bool { return playingAsset(t, p.a, p.title) != old })
		fresh := playingAsset(t, p.a, p.title)
		p.srv.Copy(streamFiles(t, p.storage, fresh, currentDir(t, p.a, fresh)))
		// nginx here serves copies: check the disk for the files a real nginx reads
		if _, err := os.Stat(filepath.Join(p.storage, "encoded", old, oldDir, "master.m3u8")); err != nil {
			t.Fatalf("the replaced recording's stream is gone from disk: %v", err)
		}

		n0 := renewals()
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`document.querySelector('.preview-video').currentTime = 1; true`, &ok),
			chromedp.Sleep(9*time.Second),
			chromedp.Poll(`(() => { const v = document.querySelector('.preview-video'); return v.currentTime > 5 && !v.paused; })()`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		); err != nil {
			var msg string
			_ = chromedp.Run(ctx, chromedp.Text(`.preview-msg`, &msg, chromedp.ByQuery))
			t.Fatalf("the open preview stopped after the replacement: %v (message %q)", err, msg)
		}
		if renewals() <= n0 {
			t.Fatal("no renewal after the replacement")
		}
		lines := sessionLines(p.logs()[before:], sid)
		if len(lines) == 0 {
			t.Fatal("no stream requests of the open preview in nginx's log")
		}
		for _, l := range lines {
			if l.asset != old || l.dir != oldDir || (l.status != "200" && l.status != "410") {
				t.Errorf("open preview: %s %s/%s", l.status, l.asset, l.dir)
			}
		}

		again := p.openTitle(t)
		if err := chromedp.Run(again, chromedp.Click(`.preview-open`), chromedp.Evaluate(awaitPlaying, &ok, awaitPromise)); err != nil {
			t.Fatalf("new preview: %v", err)
		}
		lines = sessionLines(p.logs()[before:], newestSession(t, p.a))
		if len(lines) == 0 || lines[0].asset != fresh || lines[0].status != "200" {
			t.Fatalf("new preview's requests: %+v", lines)
		}
	})
}

// playingAsset is the title's ready recording.
func playingAsset(t *testing.T, a app, title string) string {
	t.Helper()
	var id string
	if err := a.db.QueryRow(context.Background(), `SELECT id FROM assets WHERE title_id = $1 AND state = 'ready'`, title).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// newestSession is the id of the playback session opened last.
func newestSession(t *testing.T, a app) string {
	t.Helper()
	var sid string
	if err := a.db.QueryRow(context.Background(), `SELECT id FROM playback_sessions ORDER BY created_at DESC LIMIT 1`).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	return sid
}

type streamLine struct{ status, asset, dir string }

var streamLogLine = regexp.MustCompile(`\] (\d{3}) sid=(\S+) asset=(\S+) ([^/\s]+)/`)

// sessionLines are the stream requests of session sid in nginx's log.
func sessionLines(log, sid string) []streamLine {
	var out []streamLine
	for _, m := range streamLogLine.FindAllStringSubmatch(log, -1) {
		if m[2] == sid {
			out = append(out, streamLine{status: m[1], asset: m[3], dir: m[4]})
		}
	}
	return out
}
