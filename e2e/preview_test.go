//go:build e2e

package e2e

import (
	"context"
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
	streamDir := filepath.Join(storage, "encoded", asset, "stream")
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
		var ok bool
		if err := chromedp.Run(ctx,
			chromedp.Click(`.preview-open`),
			chromedp.Evaluate(awaitPlaying, &ok, awaitPromise),
		); err != nil || !ok {
			t.Fatalf("preview did not play: %v", err)
		}
		axe(t, ctx, "admin preview playing")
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
		gone := 0
		for _, l := range strings.Split(strings.TrimPrefix(p.logs(), before), "\n") {
			if strings.Contains(l, "] 410 sid=") {
				gone++
			}
		}
		mu.Lock()
		defer mu.Unlock()
		t.Logf("410s %d, failed renewals %d, renewals %d", gone, failed, renewed)
		if failed != 1 || renewed == 0 || renewed >= gone {
			t.Fatalf("410s %d, failed %d, renewals %d: want one failure and fewer renewals than 410s", gone, failed, renewed)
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
