package uploadweb_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	catalogpg "github.com/akarso/vod/internal/catalog/adapters/postgres"
	catalog "github.com/akarso/vod/internal/catalog/domain"
	identityweb "github.com/akarso/vod/internal/identity/adapters/web"
	"github.com/akarso/vod/internal/media/adapters/files"
	mediapg "github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/adapters/uploadweb"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/db/testdb"
	"github.com/akarso/vod/internal/platform/eventbus"
)

const (
	origin  = "https://vod.example.pl"
	adminID = "11111111-1111-1111-1111-111111111111"
)

type opts struct {
	limits   domain.Limits
	maxBytes int64 // tusd MaxSize; -1 = same as limits.MaxBytes
	free     int64
	disabled bool
	flaky    int // this many first Inserts fail
	baseURL  string
	// freeFn, when set, measures free space from the uploads dir (overrides free)
	freeFn func(uploadsDir string) app.FreeSpace
}

type env struct {
	srv     *httptest.Server
	pool    *pgxpool.Pool
	storage string
	title   string
}

// flakyRepo fails its first fail Inserts, like a database that blinked.
type flakyRepo struct {
	app.Repository
	fail int
}

func (f *flakyRepo) Insert(ctx context.Context, a domain.Asset) (bool, []domain.Asset, error) {
	if f.fail > 0 {
		f.fail--
		return false, nil, errors.New("db blinked")
	}
	return f.Repository.Insert(ctx, a)
}

func setup(t *testing.T, o opts) env {
	t.Helper()
	if o.limits == (domain.Limits{}) {
		o.limits = domain.Limits{MaxBytes: 1000}
	}
	if o.maxBytes == 0 {
		o.maxBytes = o.limits.MaxBytes
	}
	if o.maxBytes < 0 {
		o.maxBytes = 0
	}
	if o.free == 0 {
		o.free = 1 << 40
	}
	pool := testdb.New(t)
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	title, err := catalogpg.NewAdminRepo(pool, bus, time.Now).Create(context.Background(), catalog.TitleInput{
		Slug: "wesele", Year: 2020, DurationMin: 90,
		Texts: map[string]catalog.Translation{"pl": {Name: "Wesele", Synopsis: "Opis"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var st app.Storage
	if !o.disabled {
		s, err := files.NewStorage(dir)
		if err != nil {
			t.Fatal(err)
		}
		st = s
	}
	var repo app.Repository = mediapg.NewRepo(pool, bus, time.Now)
	if o.flaky > 0 {
		repo = &flakyRepo{Repository: repo, fail: o.flaky}
	}
	free := func(context.Context) (int64, error) { return o.free, nil }
	if o.freeFn != nil {
		free = o.freeFn(filepath.Join(dir, "uploads"))
	}
	svc := app.NewService(repo, st, mediapg.NewTitles(pool), free, o.limits, time.Now)
	u, err := uploadweb.New(uploadweb.Deps{
		Service: svc, UploadsDir: filepath.Join(dir, "uploads"), MaxBytes: o.maxBytes, BaseURL: o.baseURL,
		SameOrigin: identityweb.New(identityweb.Deps{BaseURL: origin}).SameOrigin,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route("/admin", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler { // stands in for identity's RequireAdmin
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := admin.Principal{ID: adminID, Email: "admin@example.pl", Role: "admin"}
				next.ServeHTTP(w, r.WithContext(admin.WithPrincipal(r.Context(), p)))
			})
		})
		u.Routes(r)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return env{srv: srv, pool: pool, storage: dir, title: title}
}

func metadata(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + " " + base64.StdEncoding.EncodeToString([]byte(m[k]))
	}
	return strings.Join(parts, ",")
}

func do(t *testing.T, method, u string, h map[string]string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Tus-Resumable", "1.0.0")
	if method != http.MethodHead && method != http.MethodGet {
		req.Header.Set("Origin", origin)
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func (e env) create(t *testing.T, meta map[string]string, length int) *http.Response {
	t.Helper()
	return do(t, http.MethodPost, e.srv.URL+"/admin/uploads/", map[string]string{
		"Upload-Length": strconv.Itoa(length), "Upload-Metadata": metadata(meta),
	}, nil)
}

func (e env) mustCreate(t *testing.T, length int) string {
	t.Helper()
	resp := e.create(t, map[string]string{"title_id": e.title, "filename": "Wesele.MOV"}, length)
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create = %d %s", resp.StatusCode, b)
	}
	loc := resp.Header.Get("Location")
	if !strings.Contains(loc, "/admin/uploads/") {
		t.Fatalf("Location = %q", loc)
	}
	return loc
}

func patch(t *testing.T, loc string, offset int, data []byte) *http.Response {
	t.Helper()
	return do(t, http.MethodPatch, loc, map[string]string{
		"Upload-Offset": strconv.Itoa(offset), "Content-Type": "application/offset+octet-stream",
	}, data)
}

func offsetOf(t *testing.T, loc string) int {
	t.Helper()
	resp := do(t, http.MethodHead, loc, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD = %d", resp.StatusCode)
	}
	n, err := strconv.Atoi(resp.Header.Get("Upload-Offset"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func film(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + 3)
	}
	return b
}

type row struct {
	key, name, by string
	size          int64
}

func (e env) assets(t *testing.T) []row {
	t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT original_key, original_name, coalesce(uploaded_by::text, ''), size_bytes FROM assets ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.key, &r.name, &r.by, &r.size); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (e env) uploadsEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(e.storage, "uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := []string{}
		for _, x := range entries {
			names = append(names, x.Name())
		}
		t.Fatalf("uploads/ not empty: %v", names)
	}
}

func (e env) original(t *testing.T, key string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.storage, filepath.FromSlash(key)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUpload_CreatePatchFinish(t *testing.T) {
	e := setup(t, opts{})
	data := film(30)
	loc := e.mustCreate(t, len(data))
	for off := 0; off < len(data); off += 10 {
		if resp := patch(t, loc, off, data[off:off+10]); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("PATCH at %d = %d", off, resp.StatusCode)
		}
	}
	as := e.assets(t)
	if len(as) != 1 || as[0].name != "Wesele.MOV" || as[0].size != 30 || !strings.HasPrefix(as[0].key, "originals/") || !strings.HasSuffix(as[0].key, ".mov") {
		t.Fatalf("assets = %+v", as)
	}
	if !bytes.Equal(e.original(t, as[0].key), data) {
		t.Fatal("original differs from what was sent")
	}
	e.uploadsEmpty(t)
}

// patchBroken sends a PATCH announcing a full chunk, writes only half of it
// and drops the connection, as a dying laptop Wi-Fi would.
func patchBroken(t *testing.T, loc string, offset int, chunk []byte) {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(conn)
	fmt.Fprintf(w, "PATCH %s HTTP/1.1\r\nHost: %s\r\nTus-Resumable: 1.0.0\r\nOrigin: %s\r\nUpload-Offset: %d\r\n"+
		"Content-Type: application/offset+octet-stream\r\nContent-Length: %d\r\n\r\n", u.Path, u.Host, origin, offset, len(chunk))
	_, _ = w.Write(chunk[:len(chunk)/2])
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	_ = conn.Close()
}

func TestUpload_ResumeAfterBrokenChunk(t *testing.T) {
	e := setup(t, opts{})
	data := film(40)
	loc := e.mustCreate(t, len(data))
	if resp := patch(t, loc, 0, data[:10]); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("first PATCH = %d", resp.StatusCode)
	}
	patchBroken(t, loc, 10, data[10:30])
	var off int
	deadline := time.Now().Add(10 * time.Second)
	for off = offsetOf(t, loc); off != 20 && time.Now().Before(deadline); off = offsetOf(t, loc) {
		time.Sleep(50 * time.Millisecond)
	}
	if off != 20 {
		t.Fatalf("offset after broken chunk = %d, want 20 (10 + half of 20)", off)
	}
	if resp := patch(t, loc, off, data[off:]); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resume PATCH = %d", resp.StatusCode)
	}
	as := e.assets(t)
	if len(as) != 1 {
		t.Fatalf("assets = %+v", as)
	}
	if sha256.Sum256(e.original(t, as[0].key)) != sha256.Sum256(data) {
		t.Fatal("resumed original differs from the source")
	}
}

func refused(t *testing.T, resp *http.Response, status int) {
	t.Helper()
	if resp.StatusCode != status {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d %s, want %d", resp.StatusCode, b, status)
	}
}

func TestUpload_UnknownTitle404(t *testing.T) {
	e := setup(t, opts{})
	refused(t, e.create(t, map[string]string{"title_id": uuid.NewString(), "filename": "a.mp4"}, 10), http.StatusNotFound)
	refused(t, e.create(t, map[string]string{"filename": "a.mp4"}, 10), http.StatusNotFound)
}

func TestUpload_BadExtension415(t *testing.T) {
	e := setup(t, opts{})
	refused(t, e.create(t, map[string]string{"title_id": e.title, "filename": "wesele.exe"}, 10), http.StatusUnsupportedMediaType)
}

func TestUpload_TooLarge413(t *testing.T) {
	e := setup(t, opts{})
	refused(t, e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4"}, 1001), http.StatusRequestEntityTooLarge)
	// with no tusd cap, the service's own limit answers
	e = setup(t, opts{maxBytes: -1})
	refused(t, e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4"}, 1001), http.StatusRequestEntityTooLarge)
}

func TestUpload_NoSpace507(t *testing.T) {
	e := setup(t, opts{limits: domain.Limits{MaxBytes: 1000, ReserveBytes: 50}, free: 100})
	resp := e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4"}, 60)
	refused(t, resp, http.StatusInsufficientStorage)
	if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), "space") {
		t.Fatalf("body = %q", b)
	}
}

func TestUpload_DeferredLength400(t *testing.T) {
	e := setup(t, opts{})
	resp := do(t, http.MethodPost, e.srv.URL+"/admin/uploads/", map[string]string{
		"Upload-Defer-Length": "1", "Upload-Metadata": metadata(map[string]string{"title_id": e.title, "filename": "a.mp4"}),
	}, nil)
	refused(t, resp, http.StatusBadRequest)
}

func TestUpload_Disabled503(t *testing.T) {
	e := setup(t, opts{disabled: true})
	refused(t, e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4"}, 10), http.StatusServiceUnavailable)
}

func TestUpload_ServerSetsUploader(t *testing.T) {
	e := setup(t, opts{})
	other := uuid.NewString()
	resp := e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4", "by": other}, 5)
	refused(t, resp, http.StatusCreated)
	if r := patch(t, resp.Header.Get("Location"), 0, film(5)); r.StatusCode != http.StatusNoContent {
		t.Fatalf("PATCH = %d", r.StatusCode)
	}
	if as := e.assets(t); len(as) != 1 || as[0].by != adminID {
		t.Fatalf("assets = %+v, want uploaded_by %s", as, adminID)
	}
}

func TestUpload_CrossSite403(t *testing.T) {
	e := setup(t, opts{})
	resp := do(t, http.MethodPost, e.srv.URL+"/admin/uploads/", map[string]string{
		"Origin": "https://evil.example", "Upload-Length": "10",
		"Upload-Metadata": metadata(map[string]string{"title_id": e.title, "filename": "a.mp4"}),
	}, nil)
	refused(t, resp, http.StatusForbidden)
	loc := e.mustCreate(t, 10)
	resp = do(t, http.MethodPatch, loc, map[string]string{
		"Origin": "https://evil.example", "Upload-Offset": "0", "Content-Type": "application/offset+octet-stream",
	}, film(10))
	refused(t, resp, http.StatusForbidden)
	refused(t, do(t, http.MethodDelete, loc, map[string]string{"Origin": "https://evil.example"}, nil), http.StatusForbidden)
}

func TestUpload_TerminateRemovesPartial(t *testing.T) {
	e := setup(t, opts{})
	loc := e.mustCreate(t, 20)
	if resp := patch(t, loc, 0, film(10)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PATCH = %d", resp.StatusCode)
	}
	refused(t, do(t, http.MethodDelete, loc, nil, nil), http.StatusNoContent)
	e.uploadsEmpty(t)
	if as := e.assets(t); len(as) != 0 {
		t.Fatalf("assets = %+v", as)
	}
}

func TestUpload_DownloadDisabled(t *testing.T) {
	e := setup(t, opts{})
	loc := e.mustCreate(t, 10)
	if resp := patch(t, loc, 0, film(5)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PATCH = %d", resp.StatusCode)
	}
	if resp := do(t, http.MethodGet, loc, nil, nil); resp.StatusCode == http.StatusOK {
		t.Fatal("GET served the upload")
	}
}

// The last PATCH stored every byte but saving the recording failed. The
// browser retries with HEAD, sees the upload complete and stops: that HEAD
// must finish the save, or the recording is lost while the panel says done.
func TestUpload_FinishRetriedViaHead(t *testing.T) {
	e := setup(t, opts{flaky: 1})
	data := film(10)
	loc := e.mustCreate(t, len(data))
	resp := patch(t, loc, 0, data)
	refused(t, resp, http.StatusInternalServerError)
	if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), "try again") {
		t.Fatalf("body = %q", b)
	}
	if as := e.assets(t); len(as) != 0 {
		t.Fatalf("assets after failed save = %+v", as)
	}
	if off := offsetOf(t, loc); off != len(data) {
		t.Fatalf("HEAD offset = %d", off)
	}
	as := e.assets(t)
	if len(as) != 1 || !bytes.Equal(e.original(t, as[0].key), data) {
		t.Fatalf("assets after HEAD = %+v", as)
	}
	e.uploadsEmpty(t)
}

// Behind nginx the app sees plain http; the upload URL handed to the browser
// must still be the public https one, or the page's PATCH is mixed content.
func TestUpload_LocationUsesBaseURL(t *testing.T) {
	e := setup(t, opts{baseURL: origin})
	resp := e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4"}, 10)
	refused(t, resp, http.StatusCreated)
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, origin+"/admin/uploads/") {
		t.Fatalf("Location = %q, want under %s/admin/uploads/", loc, origin)
	}
	// the request path still finds the upload
	u, _ := url.Parse(loc)
	if off := offsetOf(t, e.srv.URL+u.Path); off != 0 {
		t.Fatalf("HEAD offset = %d", off)
	}
}

// The save fails again on the browser's HEAD retry (the database is still
// down). tus-js-client 4 starts a brand-new upload on any non-2xx HEAD except
// 423, so HEAD must answer 423: the client retries the HEAD instead.
func TestUpload_HeadFinishFailureIsRetryable(t *testing.T) {
	e := setup(t, opts{flaky: 2})
	data := film(10)
	loc := e.mustCreate(t, len(data))
	refused(t, patch(t, loc, 0, data), http.StatusInternalServerError)
	resp := do(t, http.MethodHead, loc, nil, nil)
	if resp.StatusCode != http.StatusLocked || resp.Header.Get("Tus-Resumable") != "1.0.0" {
		t.Fatalf("HEAD while the save still fails = %d (Tus-Resumable %q), want 423", resp.StatusCode, resp.Header.Get("Tus-Resumable"))
	}
	if off := offsetOf(t, loc); off != len(data) {
		t.Fatalf("HEAD once the database is back: offset %d", off)
	}
	if as := e.assets(t); len(as) != 1 || !bytes.Equal(e.original(t, as[0].key), data) {
		t.Fatalf("assets = %+v", as)
	}
}

// The reply to the last PATCH is lost; the browser asks with HEAD. A saved
// upload must read as complete, or the client re-sends the whole file.
func TestUpload_HeadAfterSaveReportsDone(t *testing.T) {
	e := setup(t, opts{})
	data := film(10)
	loc := e.mustCreate(t, len(data))
	refused(t, patch(t, loc, 0, data), http.StatusNoContent)
	resp := do(t, http.MethodHead, loc, nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Upload-Offset") != "10" || resp.Header.Get("Upload-Length") != "10" {
		t.Fatalf("HEAD after save = %d offset %q length %q", resp.StatusCode, resp.Header.Get("Upload-Offset"), resp.Header.Get("Upload-Length"))
	}
	if n := len(e.assets(t)); n != 1 {
		t.Fatalf("assets = %d", n)
	}
	refused(t, do(t, http.MethodHead, e.srv.URL+"/admin/uploads/unknownid", nil, nil), http.StatusNotFound)
}

// Two uploads created at the same moment must not both count the same free space.
func TestUpload_ParallelCreatesShareFreeSpace(t *testing.T) {
	e := setup(t, opts{freeFn: func(uploads string) app.FreeSpace {
		return func(context.Context) (int64, error) {
			pending, err := files.PendingBytes(uploads, time.Now())
			time.Sleep(100 * time.Millisecond) // both checks overlap unless creation is serialised
			return 1000 - pending, err
		}
	}})
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			codes <- e.create(t, map[string]string{"title_id": e.title, "filename": "a.mp4"}, 600).StatusCode
		}()
	}
	got := []int{<-codes, <-codes}
	sort.Ints(got)
	if got[0] != http.StatusCreated || got[1] != http.StatusInsufficientStorage {
		t.Fatalf("parallel creates = %v, want one 201 and one 507", got)
	}
}

// Creation with an upload body would hold the creation lock while bytes stream.
func TestUpload_CreateWithBodyRefused(t *testing.T) {
	e := setup(t, opts{})
	resp := do(t, http.MethodPost, e.srv.URL+"/admin/uploads/", map[string]string{
		"Upload-Length": "10", "Content-Type": "application/offset+octet-stream",
		"Upload-Metadata": metadata(map[string]string{"title_id": e.title, "filename": "a.mp4"}),
	}, film(10))
	refused(t, resp, http.StatusBadRequest)
}
