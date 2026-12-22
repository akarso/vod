package doctor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	cs := doctor.Run(context.Background(), config.Config{MediaDir: media}, pinger{})
	if c, ok := find(cs, "media_titles_writable"); !ok || !c.OK {
		t.Fatalf("writable media/titles must pass: %+v ok=%v", c, ok)
	}
	if entries, _ := os.ReadDir(filepath.Join(media, "titles")); len(entries) != 0 {
		t.Fatalf("probe file left behind: %v", entries)
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := os.Chmod(filepath.Join(media, "titles"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(media, "titles"), 0o755) })
	cs = doctor.Run(context.Background(), config.Config{MediaDir: media}, pinger{})
	if c, ok := find(cs, "media_titles_writable"); !ok || c.OK || c.Detail == "" {
		t.Fatalf("read-only media/titles must fail: %+v ok=%v", c, ok)
	}
	cs = doctor.Run(context.Background(), config.Config{}, pinger{})
	if _, ok := find(cs, "media_titles_writable"); ok {
		t.Fatal("unset media_dir: no write check")
	}
}
