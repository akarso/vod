package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/akarso/vod/internal/catalog/app"
	mediadomain "github.com/akarso/vod/internal/media/domain"
)

// appStub answers like the app for the routes nginx treats specially: the upload
// route refuses a body over the app's limit with its own page (422).
func appStub() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if regexp.MustCompile(`^/admin/titles/[^/]+/images$`).MatchString(r.URL.Path) {
			r.Body = http.MaxBytesReader(w, r.Body, app.MaxImageBytes+1<<20)
			var tooBig *http.MaxBytesError
			if err := r.ParseMultipartForm(1 << 20); errors.As(err, &tooBig) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, "app: file larger than 10 MB")
				return
			}
			w.WriteHeader(http.StatusSeeOther)
			return
		}
		if regexp.MustCompile(`^/admin/titles/[^/]+/recording/[^/]+/subtitles$`).MatchString(r.URL.Path) {
			// As the real handler: it stops reading at its limit and
			// redirects with the rest of the body unread.
			r.Body = http.MaxBytesReader(w, r.Body, mediadomain.MaxSubtitleBytes+64<<10)
			var tooBig *http.MaxBytesError
			if err := r.ParseMultipartForm(mediadomain.MaxSubtitleBytes + 64<<10); errors.As(err, &tooBig) {
				http.Redirect(w, r, "/admin/titles/abc?sub_err=too_large#subtitles", http.StatusSeeOther)
				return
			}
			_, _ = io.WriteString(w, "app: subtitles")
			return
		}
		if r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/admin/uploads/") {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = io.WriteString(w, "app")
	})
}

// startNginx runs deploy/nginx/vod.conf in the real nginx image, proxying to stub.
func startNginx(t *testing.T, stub http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	conf, err := os.ReadFile("../../deploy/nginx/vod.conf")
	if err != nil {
		t.Fatal(err)
	}
	upstream := regexp.MustCompile(`server vod:8080;`)
	if !upstream.Match(conf) {
		t.Fatal("vod.conf: upstream line not found")
	}
	conf = upstream.ReplaceAll(conf, []byte(fmt.Sprintf("server %s:%d;", testcontainers.HostInternal, port)))
	inc, err := os.ReadFile("../../deploy/nginx/vod-proxy.inc")
	if err != nil {
		t.Fatal(err)
	}
	file := func(path string, data []byte) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: bytes.NewReader(data), ContainerFilePath: path, FileMode: 0o644}
	}
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "nginx:1.29-alpine",
			ExposedPorts: []string{"80/tcp"},
			Files: []testcontainers.ContainerFile{
				file("/etc/nginx/conf.d/default.conf", conf),
				file("/etc/nginx/vod-proxy.inc", inc),
				file("/srv/vod/media/titles/x/a.png", []byte("png")),
				file("/srv/vod/media/titles/x/a.html", []byte("<script>")),
			},
			HostAccessPorts: []int{port},
			WaitingFor:      wait.ForListeningPort("80/tcp"),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	base, err := c.PortEndpoint(ctx, "80/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func multipartBody(t *testing.T, size int) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("image", "big.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(make([]byte, size))
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestNginx_RealConfig(t *testing.T) {
	base := startNginx(t, appStub())

	// a 12 MB photo reaches the app, which answers with its own message, not nginx's 413
	body, ct := multipartBody(t, 12<<20)
	resp, err := http.Post(base+"/admin/titles/abc/images", ct, body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(b), "app: file larger") {
		t.Fatalf("12 MB upload: %d %q", resp.StatusCode, b)
	}

	// a subtitle file over the app's 1 MB, up to nginx's 4m, reaches the app,
	// whose redirect (with the body partly unread) comes back, not a 502;
	// above 4m nginx answers with the same redirect, not its bare 413
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, size := range []int{1<<20 + 200<<10, 3<<20 + 900<<10, 6 << 20} {
		for range 5 {
			body, ct = multipartBody(t, size)
			resp, err = noFollow.Post(base+"/admin/titles/abc/recording/def/subtitles", ct, body)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "sub_err=too_large") {
				t.Fatalf("%d B subtitles: %d %q", size, resp.StatusCode, resp.Header.Get("Location"))
			}
		}
	}

	// a recording chunk (32 MiB by default) passes; a body above 40m does not
	for _, c := range []struct {
		size int
		want int
	}{{33 << 20, http.StatusNoContent}, {41 << 20, http.StatusRequestEntityTooLarge}} {
		req, err := http.NewRequest(http.MethodPatch, base+"/admin/uploads/x", bytes.NewReader(make([]byte, c.size)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/offset+octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Fatalf("PATCH of %d MiB: %d, want %d", c.size>>20, resp.StatusCode, c.want)
		}
	}

	// other routes keep the 1 MB limit
	resp, err = http.Post(base+"/admin/titles", "application/x-www-form-urlencoded", bytes.NewReader(make([]byte, 2<<20)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("2 MB form outside the upload route: %d", resp.StatusCode)
	}

	// panel images are served from disk with nosniff; non-images are not served
	resp, err = http.Get(base + "/media/titles/x/a.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("panel image: %d nosniff=%q", resp.StatusCode, resp.Header.Get("X-Content-Type-Options"))
	}
	resp, err = http.Get(base + "/media/titles/x/a.html")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("html under /media/: %d", resp.StatusCode)
	}
}
