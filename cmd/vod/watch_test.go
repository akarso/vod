package main

import (
	"context"
	"io"
	"mime/quotedprintable"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/akarso/vod/internal/notification/adapters/smtp/smtptest"
	"github.com/akarso/vod/internal/platform/db/testdb"
	playbackweb "github.com/akarso/vod/internal/playback/adapters/web"
)

func isNotFoundJSON(rec *httptest.ResponseRecorder) bool {
	return rec.Code == 404 && strings.TrimSpace(rec.Body.String()) == `{"error":"not_found"}` && rec.Header().Get("Content-Type") == "application/json"
}

// /watch belongs to the player's JSON in both modes: never the storefront
// page, never a 405.
func TestWatchRoutes_AccountsOff(t *testing.T) {
	play := playbackweb.New(playbackweb.Deps{SameOrigin: func(h http.Handler) http.Handler { return h }})
	guard := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusUnauthorized) })
	}
	for _, accounts := range []bool{false, true} {
		r := chi.NewRouter()
		mountWatch(r, accounts, play, guard)
		r.Handle("/*", http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusTeapot) }))
		do := func(method, path string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			return rec
		}
		var paths [][2]string
		if accounts {
			paths = [][2]string{{"GET", "/watch/x/stream"}, {"POST", "/watch/nope"}, {"GET", "/watch/"}, {"PUT", "/watch/sessions/x/renew"}}
			if rec := do("POST", "/watch/x/stream"); rec.Code != 401 {
				t.Errorf("accounts on: the stream route is not behind the guard: %d", rec.Code)
			}
		} else {
			paths = [][2]string{{"GET", "/watch/x/stream"}, {"POST", "/watch/x/stream"}, {"POST", "/watch/sessions/x/renew"}, {"GET", "/watch"}}
		}
		for _, p := range paths {
			if rec := do(p[0], p[1]); !isNotFoundJSON(rec) {
				t.Errorf("accounts %v: %s %s = %d %q", accounts, p[0], p[1], rec.Code, rec.Body.String())
			}
		}
	}
}

var loginLinkRe = regexp.MustCompile(`https://vod\.example\.pl/account/login/verify\?token=[A-Za-z0-9_-]+`)

// The real serve, database and adapters: a signed-in viewer opens a free
// title, the right is stored once; switching free off stops the renewal,
// switching it back on lets it renew again.
func TestWatch_WiredEndToEnd(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	title, asset := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO titles (id, slug, published, first_published_at, free_for_viewers) VALUES ($1, 'wesele', true, now(), true)`, title)
	exec(`INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id)
		VALUES ($1, $2, 'ready', $3, 'a.mov', 1, $4)`, asset, title, "originals/"+asset, asset)
	exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ($1, 'stream-1', 'current')`, asset)

	addr := freeLocalAddr(t)
	smtpSrv := smtptest.Start(t)
	storage := t.TempDir()
	env := func(k string) string {
		return map[string]string{
			"VOD_DATABASE_URL": pool.Config().ConnString(), "VOD_HTTP_ADDR": addr, "VOD_BASE_URL": "https://vod.example.pl",
			"VOD_SMTP_ADDR": smtpSrv.Addr(), "VOD_SMTP_TLS": "none", "VOD_SMTP_FROM": "no-reply@vod.example.pl",
			"VOD_VIEWER_ACCOUNTS": "true", "VOD_STORAGE_DIR": storage, "VOD_STREAM_SECRET": strings.Repeat("s", 43),
		}[k]
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan int, 1)
	var errBuf strings.Builder
	errOut := &syncWriter{w: &errBuf}
	go func() { done <- run(runCtx, []string{"serve"}, io.Discard, errOut, env) }()
	defer func() { cancel(); <-done }()

	base := "http://" + addr
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(path string, form url.Values, c *http.Cookie) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", base+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://vod.example.pl")
		if c != nil {
			req.AddCookie(c)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	for i := 0; ; i++ {
		if resp, err := client.Get(base + "/healthz"); err == nil {
			resp.Body.Close()
			break
		}
		if i == 50 {
			errOut.mu.Lock()
			defer errOut.mu.Unlock()
			t.Fatalf("serve did not start: %s", errBuf.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if resp, _ := post("/account/login", url.Values{"email": {"widz@example.pl"}}, nil); resp.StatusCode != 200 {
		t.Fatalf("login request: %d", resp.StatusCode)
	}
	var link string
	for i := 0; link == "" && i < 100; i++ {
		if m := smtpSrv.Mail(); len(m) > 0 {
			dec, _ := io.ReadAll(quotedprintable.NewReader(strings.NewReader(m[0].Data)))
			link = loginLinkRe.FindString(string(dec))
		}
		time.Sleep(50 * time.Millisecond)
	}
	u, err := url.Parse(link)
	if err != nil || link == "" {
		t.Fatalf("no login link: %q", link)
	}
	resp, _ := post("/account/login/verify", url.Values{"token": {u.Query().Get("token")}}, nil)
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "vod_session" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("verify: %d, no viewer cookie", resp.StatusCode)
	}

	resp, body := post("/watch/"+title+"/stream", nil, cookie)
	if resp.StatusCode != 200 || !strings.Contains(body, `"asset":"`+asset+`"`) || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("open: %d %s", resp.StatusCode, body)
	}
	var rights, sessions int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM entitlements WHERE source = 'free_offer' AND title_id = $1),
		(SELECT count(*) FROM playback_sessions WHERE kind = 'viewer' AND title_id = $1)`, title).Scan(&rights, &sessions); err != nil || rights != 1 || sessions != 1 {
		t.Fatalf("rights %d, sessions %d, %v", rights, sessions, err)
	}
	sid := regexp.MustCompile(`"sid":"([^"]+)"`).FindStringSubmatch(body)[1]
	renew := "/watch/sessions/" + sid + "/renew"
	exec(`UPDATE titles SET free_for_viewers = false WHERE id = $1`, title)
	if resp, body := post(renew, nil, cookie); resp.StatusCode != 403 || !strings.Contains(body, `"forbidden"`) {
		t.Fatalf("renew with free off: %d %s", resp.StatusCode, body)
	}
	exec(`UPDATE titles SET free_for_viewers = true WHERE id = $1`, title)
	if resp, body := post(renew, nil, cookie); resp.StatusCode != 200 {
		t.Fatalf("renew with free on again: %d %s", resp.StatusCode, body)
	}
	exec(`UPDATE titles SET published = false WHERE id = $1`, title)
	if resp, body := post(renew, nil, cookie); resp.StatusCode != 403 || !strings.Contains(body, `"forbidden"`) {
		t.Fatalf("renew after unpublishing: %d %s", resp.StatusCode, body)
	}
	exec(`UPDATE titles SET published = true WHERE id = $1`, title)
	// At the hourly limit a start is refused: 30 sessions in the last hour.
	exec(`INSERT INTO playback_sessions (id, kind, account_id, title_id, asset_id, stream_dir, created_at)
		SELECT substr(md5(random()::text || g), 1, 22), 'viewer', u.id, $1, $2, 'stream-1', now()
		FROM users u, generate_series(1, 29) g WHERE u.email = 'widz@example.pl'`, title, asset)
	if resp, body := post("/watch/"+title+"/stream", nil, cookie); resp.StatusCode != 429 || !strings.Contains(body, `"limit"`) {
		t.Fatalf("31st start: %d %s", resp.StatusCode, body)
	}
}

// syncWriter lets the test read serve's stderr while serve writes it.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
