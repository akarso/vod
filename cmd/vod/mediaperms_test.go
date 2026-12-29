package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/config"
)

func TestMediaFixPermissions(t *testing.T) {
	var out bytes.Buffer
	if err := runMediaFixPermissions(env{ctx: t.Context(), cfg: config.Config{}, stdout: &out}); err == nil || !strings.Contains(err.Error(), "storage_dir") {
		t.Fatalf("no storage_dir: %v", err)
	}
	dir := t.TempDir()
	restore := geteuid
	geteuid = func() int { return 0 }
	err := runMediaFixPermissions(env{ctx: t.Context(), cfg: config.Config{StorageDir: dir}, stdout: &out})
	geteuid = restore
	if err == nil || !strings.Contains(err.Error(), "run as the owner of storage_dir") {
		t.Fatalf("as root: %v", err)
	}
	if err := runMediaFixPermissions(env{ctx: t.Context(), cfg: config.Config{StorageDir: dir}, stdout: &out}); err != nil || !strings.HasPrefix(out.String(), "fixed ") {
		t.Fatalf("run = %v, %q", err, out.String())
	}
	if _, ok := commands()["media:fix-permissions"]; !ok {
		t.Fatal("command not registered")
	}
}
