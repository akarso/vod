package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/config"
)

func TestHumanSize(t *testing.T) {
	for _, c := range []struct {
		b      int64
		locale string
		want   string
	}{
		{4831838208, "pl", "4,5 GB"},
		{4831838208, "en", "4.5 GB"},
		{200 << 30, "pl", "200 GB"},
		{734003200, "pl", "700 MB"},
		{1536 << 10, "pl", "1,5 MB"},
	} {
		if got := humanSize(c.b, c.locale); got != c.want {
			t.Errorf("humanSize(%d, %s) = %q, want %q", c.b, c.locale, got, c.want)
		}
	}
}

func TestMediaStorageDir_NotUnderMediaDir(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "media", "rec"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "media", "rec"), filepath.Join(base, "link-into-media")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		media, storage string
		ok             bool
	}{
		{filepath.Join(base, "media"), filepath.Join(base, "storage"), true},
		{filepath.Join(base, "media"), filepath.Join(base, "media", "storage"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "media"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "media-storage"), true},
		{"", filepath.Join(base, "storage"), true},
		{filepath.Join(base, "media"), filepath.Join(base, "media", "..recordings"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "link-into-media"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "not-yet", "storage"), true},
	} {
		err := checkStorageDir(config.Config{MediaDir: c.media, StorageDir: c.storage})
		if (err == nil) != c.ok {
			t.Errorf("media %q storage %q: err = %v", c.media, c.storage, err)
		}
		if err != nil && !strings.Contains(err.Error(), "media_dir") {
			t.Errorf("error does not name media_dir: %v", err)
		}
	}
}

// The free space serve reports to new uploads leaves out what uploads in progress will still write.
func TestFreeForUploads_SubtractsPending(t *testing.T) {
	dir := t.TempDir()
	uploads := filepath.Join(dir, "uploads")
	if err := os.MkdirAll(uploads, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := freeForUploads(dir)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uploads, "x.info"), []byte(`{"ID":"x","Size":1099511627776}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uploads, "x"), nil, 0o644); err != nil { // tusd creates it empty
		t.Fatal(err)
	}
	after, err := freeForUploads(dir)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d := before - after; d < 1<<40-1<<30 || d > 1<<40+1<<30 {
		t.Fatalf("free went from %d to %d; want about 1 TiB less", before, after)
	}
}
