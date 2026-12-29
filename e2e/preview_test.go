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

	"github.com/akarso/vod/internal/platform/testnginx"
)

type previewEnv struct {
	a       app
	browser context.Context // signed in once: the app limits sign-ins per address
	nginx   string          // base URL of nginx in front of serve
	logs    func() string
	title   string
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
	enc := exec.Command(a.bin, "encoder")
	enc.Env = a.env
	var encLog strings.Builder
	enc.Stdout, enc.Stderr = &encLog, &encLog
	if err := enc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = enc.Process.Signal(os.Interrupt); _ = enc.Wait() }()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		var state string
		if err := a.db.QueryRow(ctx, `SELECT state FROM assets WHERE id = $1`, asset).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recording not ready (state %s):\n%s", state, encLog.String())
		}
		time.Sleep(250 * time.Millisecond)
	}

	files := map[string][]byte{}
	var dir string
	if err := a.db.QueryRow(ctx, `SELECT dir FROM asset_stream_dirs WHERE asset_id = $1 AND state = 'current'`, asset).Scan(&dir); err != nil {
		t.Fatal(err)
	}
	streamDir := filepath.Join(storage, "encoded", asset, dir)
	if err := filepath.WalkDir(streamDir, func(p string, d fs.DirEntry, err error) error {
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
	target, _ := url.Parse(a.base)
	base, logs := testnginx.Start(t, testnginx.Options{Upstream: httputil.NewSingleHostReverseProxy(target), Secret: e2eStreamSecret, Files: files})
	// Same host as serve (cookies are per host, not per port): signing in on serve signs in through nginx too.
	base = strings.Replace(base, "localhost", "127.0.0.1", 1)
	bctx := browser(t)
	signInAdmin(t, a, bctx, "editor@example.pl", 1)
	return previewEnv{a: a, browser: bctx, nginx: base, logs: logs, title: title}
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
}
