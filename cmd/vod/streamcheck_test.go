package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/doctor"
	playbackapp "github.com/akarso/vod/internal/playback/app"
)

const (
	readyA = "11111111-1111-1111-1111-111111111111"
	readyB = "22222222-2222-2222-2222-222222222222"
)

func checkNamed(t *testing.T, cs []doctor.Check, name string) doctor.Check {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %s check in %+v", name, cs)
	return doctor.Check{}
}

func streamDirFor(t *testing.T, storage, id string, dirMode, fileMode os.FileMode) {
	t.Helper()
	streamDirAt(t, storage, id, "stream", dirMode, fileMode)
}

func streamDirAt(t *testing.T, storage, id, dir string, dirMode, fileMode os.FileMode) {
	t.Helper()
	d := filepath.Join(storage, "encoded", id, dir)
	if err := os.MkdirAll(d, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "master.m3u8"), []byte("#EXTM3U\n"), fileMode); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(filepath.Join(d, "master.m3u8"), fileMode)
	_ = os.Chmod(d, dirMode)
}

func TestStreamChecks_Nginx(t *testing.T) {
	var lastPath string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		rw.WriteHeader(status)
	}))
	defer srv.Close()
	cfg := config.Config{StorageDir: t.TempDir(), StreamSecret: strings.Repeat("s", 43), StreamTTL: 10 * time.Minute, NginxURL: srv.URL}
	st, err := mediafiles.NewStorage(cfg.StorageDir)
	if err != nil || st.WriteStreamCheck() != nil {
		t.Fatal(err)
	}
	none := func(context.Context) ([]playbackapp.ReadyAsset, error) { return nil, nil }
	for code, want := range map[int]string{
		200: "",
		403: "nginx and the app hold different stream secrets",
		404: "nginx cannot see the recording files (mount, permissions)",
		502: "502",
	} {
		status = code
		c := checkNamed(t, streamChecks(t.Context(), cfg, none, srv.Client()), "stream_nginx")
		if c.OK != (code == 200) || !strings.Contains(c.Detail, want) {
			t.Errorf("%d: %+v", code, c)
		}
	}
	if !strings.HasPrefix(lastPath, "/stream/") || !strings.HasSuffix(lastPath, "/_check/stream/check.m3u8") {
		t.Errorf("fetched %q", lastPath)
	}
	// nginx answers 403 for unreadable files too: with the files locked away the
	// operator is sent to the permissions, not to the secret
	status = 403
	enc := filepath.Join(cfg.StorageDir, "encoded")
	_ = os.Chmod(enc, 0o700)
	c := checkNamed(t, streamChecks(t.Context(), cfg, none, srv.Client()), "stream_nginx")
	if c.OK || strings.Contains(c.Detail, "secrets") || !strings.Contains(c.Detail, "media:fix-permissions") {
		t.Errorf("403 with encoded/ 0700: %+v", c)
	}
	_ = os.Chmod(enc, 0o750)
	srv.Close()
	c = checkNamed(t, streamChecks(t.Context(), cfg, none, http.DefaultClient), "stream_nginx")
	if c.OK || !strings.Contains(c.Detail, "cannot reach nginx at "+srv.URL) {
		t.Errorf("closed: %+v", c)
	}
	cfg.NginxURL = ""
	cfg.BaseURL = srv.URL
	if c := checkNamed(t, streamChecks(t.Context(), cfg, none, http.DefaultClient), "stream_nginx"); !strings.Contains(c.Detail, srv.URL) {
		t.Errorf("base_url fallback: %+v", c)
	}
}

func TestStreamChecks_SecretAndFiles(t *testing.T) {
	storage := t.TempDir()
	cfg := config.Config{StorageDir: storage, StreamTTL: 10 * time.Minute, NginxURL: "http://127.0.0.1:1"}
	ready := func(context.Context) ([]playbackapp.ReadyAsset, error) {
		return []playbackapp.ReadyAsset{{ID: readyA, Dir: "stream"}, {ID: readyB, Dir: "stream"}}, nil
	}
	streamDirFor(t, storage, readyA, 0o750, 0o640)
	streamDirFor(t, storage, readyB, 0o750, 0o600)

	cs := streamChecks(t.Context(), cfg, ready, http.DefaultClient)
	if c := checkNamed(t, cs, "stream_secret"); c.OK || !strings.Contains(c.Detail, "set VOD_STREAM_SECRET (see deploy/README.md)") {
		t.Errorf("no secret: %+v", c)
	}
	c := checkNamed(t, cs, "stream_files")
	if c.OK || !strings.Contains(c.Detail, readyB) || strings.Contains(c.Detail, readyA) || !strings.Contains(c.Detail, "run vod media:fix-permissions") {
		t.Errorf("0600 file: %+v", c)
	}
	_ = os.Chmod(filepath.Join(storage, "encoded", readyB, "stream", "master.m3u8"), 0o640)
	// a fixed playlist with a segment still 0600: nginx would refuse the segment
	seg := filepath.Join(storage, "encoded", readyB, "stream", "v360", "1.m4s")
	_ = os.MkdirAll(filepath.Dir(seg), 0o750)
	_ = os.WriteFile(seg, []byte("s"), 0o600)
	_ = os.Chmod(seg, 0o600)
	if c := checkNamed(t, streamChecks(t.Context(), cfg, ready, http.DefaultClient), "stream_files"); c.OK || !strings.Contains(c.Detail, readyB) {
		t.Errorf("0600 segment: %+v", c)
	}
	_ = os.Chmod(seg, 0o640)
	cfg.StreamSecret = strings.Repeat("s", 43)
	cs = streamChecks(t.Context(), cfg, ready, http.DefaultClient)
	if c := checkNamed(t, cs, "stream_files"); !c.OK {
		t.Errorf("good modes: %+v", c)
	}
	if c := checkNamed(t, cs, "stream_secret"); !c.OK {
		t.Errorf("secret set: %+v", c)
	}
	// nginx must also pass through encoded/<id>/ and encoded/
	for _, d := range []string{filepath.Join(storage, "encoded", readyA), filepath.Join(storage, "encoded")} {
		_ = os.Chmod(d, 0o700)
		if c := checkNamed(t, streamChecks(t.Context(), cfg, ready, http.DefaultClient), "stream_files"); c.OK {
			t.Errorf("%s 0700: %+v", d, c)
		}
		_ = os.Chmod(d, 0o750)
	}
	if cs := streamChecks(t.Context(), config.Config{}, ready, http.DefaultClient); len(cs) != 0 {
		t.Errorf("without storage_dir: %+v", cs)
	}
}

// serve's composition writes the file doctor fetches through nginx.
func TestNewPlayback_WritesStreamCheck(t *testing.T) {
	storage := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{StorageDir: storage, StreamSecret: strings.Repeat("s", 43), StreamTTL: 10 * time.Minute}
	if _, err := newPlayback(cfg, nil, func(h http.Handler) http.Handler { return h }, nil, log); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(storage, "encoded", "_check", "stream", "check.m3u8")); err != nil {
		t.Fatal(err)
	}
}

// The check file is diagnostics only: if it cannot be written (full disk,
// encoded/ not ours), serve starts anyway and says so; doctor reports the rest.
func TestNewPlayback_CheckFileFailureIsNotFatal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only directory")
	}
	storage := t.TempDir()
	enc := filepath.Join(storage, "encoded")
	if err := os.MkdirAll(enc, 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(enc, 0o500) // cannot create _check
	t.Cleanup(func() { _ = os.Chmod(enc, 0o750) })
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	cfg := config.Config{StorageDir: storage, StreamSecret: strings.Repeat("s", 43), StreamTTL: 10 * time.Minute}
	w, err := newPlayback(cfg, nil, func(h http.Handler) http.Handler { return h }, nil, log)
	if err != nil || w == nil {
		t.Fatalf("newPlayback = %v, %v", w, err)
	}
	if !strings.Contains(logs.String(), "stream check file") {
		t.Fatalf("no warning logged:\n%s", logs.String())
	}
	if info, _ := os.Stat(enc); info.Mode().Perm() != 0o500 {
		t.Fatalf("serve changed encoded/ to %v; only the encoder sets modes", info.Mode().Perm())
	}
}

// nginx's group may pass through storage_dir to encoded/, but not into the originals.
func TestStreamChecks_PrivateDirs(t *testing.T) {
	storage := t.TempDir()
	if _, err := mediafiles.NewStorage(storage); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{StorageDir: storage, StreamTTL: 10 * time.Minute}
	none := func(context.Context) ([]playbackapp.ReadyAsset, error) { return nil, nil }
	if c := checkNamed(t, streamChecks(t.Context(), cfg, none, http.DefaultClient), "storage_private"); !c.OK {
		t.Errorf("fresh storage: %+v", c)
	}
	_ = os.Chmod(filepath.Join(storage, "originals"), 0o750)
	c := checkNamed(t, streamChecks(t.Context(), cfg, none, http.DefaultClient), "storage_private")
	if c.OK || !strings.Contains(c.Detail, "originals") || !strings.Contains(c.Detail, "run vod media:fix-permissions") {
		t.Errorf("originals 0750: %+v", c)
	}
}

func TestStreamChecks_UsesCurrentDir(t *testing.T) {
	storage := t.TempDir()
	cfg := config.Config{StorageDir: storage, StreamTTL: 10 * time.Minute, NginxURL: "http://127.0.0.1:1"}
	streamDirAt(t, storage, readyA, "stream-1", 0o750, 0o640)
	ready := func(context.Context) ([]playbackapp.ReadyAsset, error) {
		return []playbackapp.ReadyAsset{{ID: readyA, Dir: "stream-1"}}, nil
	}
	if c := checkNamed(t, streamChecks(t.Context(), cfg, ready, http.DefaultClient), "stream_files"); !c.OK {
		t.Fatalf("readable stream-1, no stream: %+v", c)
	}
	_ = os.Chmod(filepath.Join(storage, "encoded", readyA, "stream-1", "master.m3u8"), 0o600)
	if c := checkNamed(t, streamChecks(t.Context(), cfg, ready, http.DefaultClient), "stream_files"); c.OK {
		t.Fatalf("0600 in stream-1: %+v", c)
	}
}

func TestStreamChecks_ReadyWithoutCurrentRow(t *testing.T) {
	storage := t.TempDir()
	cfg := config.Config{StorageDir: storage, StreamTTL: 10 * time.Minute, NginxURL: "http://127.0.0.1:1"}
	streamDirFor(t, storage, readyA, 0o750, 0o640)
	ready := func(context.Context) ([]playbackapp.ReadyAsset, error) {
		return []playbackapp.ReadyAsset{{ID: readyA}}, nil
	}
	c := checkNamed(t, streamChecks(t.Context(), cfg, ready, http.DefaultClient), "stream_files")
	want := "recording " + readyA + " has no current stream directory; if encoded/" + readyA +
		"/stream is complete: INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ('" + readyA + "', 'stream', 'current')"
	if c.OK || !strings.Contains(c.Detail, want) {
		t.Fatalf("no current row: %+v", c)
	}
}

// A current directory gone from disk (a restore that skipped it) is
// reported as missing, not as a permissions problem.
func TestStreamChecks_CurrentDirMissing(t *testing.T) {
	storage := t.TempDir()
	cfg := config.Config{StorageDir: storage, StreamTTL: 10 * time.Minute, NginxURL: "http://127.0.0.1:1"}
	streamDirFor(t, storage, readyA, 0o750, 0o640)
	ready := func(context.Context) ([]playbackapp.ReadyAsset, error) {
		return []playbackapp.ReadyAsset{{ID: readyA, Dir: "stream-2"}}, nil
	}
	c := checkNamed(t, streamChecks(t.Context(), cfg, ready, http.DefaultClient), "stream_files")
	if c.OK || !strings.Contains(c.Detail, "recording "+readyA+": current stream directory encoded/"+readyA+"/stream-2 is missing") ||
		strings.Contains(c.Detail, "fix-permissions") {
		t.Fatalf("missing current dir: %+v", c)
	}
}
