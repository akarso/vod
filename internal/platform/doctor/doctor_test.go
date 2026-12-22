package doctor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/doctor"
)

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

func find(cs []doctor.Check, name string) (doctor.Check, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return doctor.Check{}, false
}

func TestDoctor_ReportsDBDown(t *testing.T) {
	cs := doctor.Run(context.Background(), config.Config{}, pinger{err: errors.New("refused")})
	c, ok := find(cs, "database")
	if !ok || c.OK || c.Detail == "" {
		t.Fatalf("database check = %+v ok=%v", c, ok)
	}
	if doctor.AllOK(cs) {
		t.Fatal("AllOK = true with failing check")
	}
}

func TestDoctor_DBUpIsOK(t *testing.T) {
	cs := doctor.Run(context.Background(), config.Config{}, pinger{})
	if c, _ := find(cs, "database"); !c.OK {
		t.Fatalf("database check = %+v", c)
	}
}

func TestDoctor_ThemeDirMissingIsReported(t *testing.T) {
	cs := doctor.Run(context.Background(), config.Config{ThemeDir: "/does/not/exist"}, pinger{})
	if c, ok := find(cs, "theme_dir"); !ok || c.OK {
		t.Fatalf("theme_dir check = %+v ok=%v", c, ok)
	}
}

func TestDoctor_MediaDir(t *testing.T) {
	cs := doctor.Run(context.Background(), config.Config{MediaDir: "/does/not/exist"}, pinger{})
	if c, ok := find(cs, "media_dir"); !ok || c.OK {
		t.Fatalf("missing media_dir must fail: %+v ok=%v", c, ok)
	}
	cs = doctor.Run(context.Background(), config.Config{MediaDir: t.TempDir()}, pinger{})
	if c, ok := find(cs, "media_dir"); !ok || !c.OK {
		t.Fatalf("existing media_dir must pass: %+v ok=%v", c, ok)
	}
	cs = doctor.Run(context.Background(), config.Config{}, pinger{})
	if _, ok := find(cs, "media_dir"); ok {
		t.Fatal("unset media_dir is not checked")
	}
}

func TestDoctor_MediaTitlesWritable(t *testing.T) {
	media := t.TempDir()
	titles := filepath.Join(media, "titles")
	// missing: reported, and never created (doctor may run as another user than serve)
	cs := doctor.Run(context.Background(), config.Config{MediaDir: media}, pinger{})
	if c, ok := find(cs, "media_titles_writable"); !ok || c.OK || !strings.Contains(c.Detail, "missing") {
		t.Fatalf("missing media/titles must fail: %+v ok=%v", c, ok)
	}
	if _, err := os.Stat(titles); !os.IsNotExist(err) {
		t.Fatalf("doctor created media/titles: %v", err)
	}
	if err := os.Mkdir(titles, 0o755); err != nil {
		t.Fatal(err)
	}
	cs = doctor.Run(context.Background(), config.Config{MediaDir: media}, pinger{})
	if c, ok := find(cs, "media_titles_writable"); !ok || !c.OK || !strings.Contains(c.Detail, "owner uid") {
		t.Fatalf("writable media/titles must pass and name its owner: %+v ok=%v", c, ok)
	}
	if entries, _ := os.ReadDir(titles); len(entries) != 0 {
		t.Fatalf("probe file left behind: %v", entries)
	}
	cs = doctor.Run(context.Background(), config.Config{}, pinger{})
	if _, ok := find(cs, "media_titles_writable"); ok {
		t.Fatal("unset media_dir: no write check")
	}
}

// Run as root the write probe proves nothing about the app user: refuse to call it OK.
func TestDoctor_MediaTitlesAsRootIsNotOK(t *testing.T) {
	media := t.TempDir()
	if err := os.Mkdir(filepath.Join(media, "titles"), 0o755); err != nil {
		t.Fatal(err)
	}
	restore := doctor.SetEUIDForTest(0)
	defer restore()
	cs := doctor.Run(context.Background(), config.Config{MediaDir: media}, pinger{})
	if c, ok := find(cs, "media_titles_writable"); !ok || c.OK || !strings.Contains(c.Detail, "sudo -u") {
		t.Fatalf("as root: %+v ok=%v", c, ok)
	}
}

func TestDoctor_MediaTitlesReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	media := t.TempDir()
	titles := filepath.Join(media, "titles")
	if err := os.Mkdir(titles, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(titles, 0o755) })
	cs := doctor.Run(context.Background(), config.Config{MediaDir: media}, pinger{})
	if c, ok := find(cs, "media_titles_writable"); !ok || c.OK {
		t.Fatalf("read-only media/titles must fail: %+v ok=%v", c, ok)
	}
}

func TestDoctor_StorageDir(t *testing.T) {
	if _, ok := find(doctor.Run(context.Background(), config.Config{}, pinger{}), "storage_dir"); ok {
		t.Fatal("unset storage_dir: no check")
	}
	missing := filepath.Join(t.TempDir(), "storage")
	cs := doctor.Run(context.Background(), config.Config{StorageDir: missing}, pinger{})
	if c, ok := find(cs, "storage_dir"); !ok || c.OK || !strings.Contains(c.Detail, "missing") {
		t.Fatalf("missing storage_dir must fail: %+v ok=%v", c, ok)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("doctor created storage_dir: %v", err)
	}
	dir := t.TempDir()
	cs = doctor.Run(context.Background(), config.Config{StorageDir: dir}, pinger{})
	if c, ok := find(cs, "storage_dir"); !ok || !c.OK || !strings.Contains(c.Detail, "GB free") || !strings.Contains(c.Detail, "owner uid") {
		t.Fatalf("writable storage_dir: %+v ok=%v", c, ok)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("doctor left files: %v", entries)
	}
	restore := doctor.SetEUIDForTest(0)
	defer restore()
	cs = doctor.Run(context.Background(), config.Config{StorageDir: dir}, pinger{})
	if c, ok := find(cs, "storage_dir"); !ok || c.OK {
		t.Fatalf("as root: %+v ok=%v", c, ok)
	}
}
