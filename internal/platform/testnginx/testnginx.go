// Package testnginx runs deploy/nginx/vod.conf in the real nginx image for
// tests, in front of a handler standing in for the app.
package testnginx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Image is the nginx image the deployment uses.
const Image = "nginx:1.29-alpine"

// Options configure the container.
type Options struct {
	// Upstream answers what nginx proxies to the app.
	Upstream http.Handler
	// Secret goes into /etc/nginx/conf.d/vod-stream-secret.inc (empty too).
	Secret string
	// Files are copied into the container (absolute paths), mode 0644.
	Files map[string][]byte
}

// Deploy is the repository's deploy/ directory.
func Deploy() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "deploy")
}

var upstreamLine = regexp.MustCompile(`server vod:8080;`)

// Start runs nginx and returns its base URL and a function reading the
// container's log (nginx logs to stdout and stderr).
func Start(t *testing.T, o Options) (base string, logs func() string) {
	t.Helper()
	srv := httptest.NewServer(o.Upstream)
	t.Cleanup(srv.Close)
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(Deploy(), "nginx", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	conf := read("vod.conf")
	if !upstreamLine.Match(conf) {
		t.Fatal("vod.conf: upstream line not found")
	}
	conf = upstreamLine.ReplaceAll(conf, []byte(fmt.Sprintf("server %s:%d;", testcontainers.HostInternal, port)))
	file := func(path string, data []byte) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: bytes.NewReader(data), ContainerFilePath: path, FileMode: 0o644}
	}
	files := []testcontainers.ContainerFile{
		file("/etc/nginx/conf.d/default.conf", conf),
		file("/etc/nginx/vod-proxy.inc", read("vod-proxy.inc")),
		file("/etc/nginx/vod-stream.inc", read("vod-stream.inc")),
		file("/etc/nginx/conf.d/vod-stream-secret.inc", []byte(fmt.Sprintf("set $vod_stream_secret %q;\n", o.Secret))),
	}
	for p, b := range o.Files {
		files = append(files, file(p, b))
	}
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:           Image,
			ExposedPorts:    []string{"80/tcp"},
			Files:           files,
			HostAccessPorts: []int{port},
			WaitingFor:      wait.ForListeningPort("80/tcp"),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	base, err = c.PortEndpoint(ctx, "80/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	return base, func() string {
		r, err := c.Logs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		b, _ := io.ReadAll(r)
		return string(b)
	}
}
