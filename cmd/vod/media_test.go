package main

import (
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
	for _, c := range []struct {
		media, storage string
		ok             bool
	}{
		{filepath.Join(base, "media"), filepath.Join(base, "storage"), true},
		{filepath.Join(base, "media"), filepath.Join(base, "media", "storage"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "media"), false},
		{filepath.Join(base, "media"), filepath.Join(base, "media-storage"), true},
		{"", filepath.Join(base, "storage"), true},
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
