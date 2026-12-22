package files_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/catalog/adapters/files"
)

func TestImageStore_PutDelete(t *testing.T) {
	ctx := context.Background()
	media := t.TempDir()
	s, err := files.NewImageStore(media)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "titles/a/x.jpg", strings.NewReader("jpeg")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(media, "titles/a/x.jpg"))
	if err != nil || string(b) != "jpeg" {
		t.Fatalf("file = %q, %v", b, err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(media, "titles/a/*.tmp*")); len(tmp) != 0 {
		t.Fatalf("temp files left: %v", tmp)
	}
	if err := s.Delete(ctx, "titles/a/x.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(media, "titles/a/x.jpg")); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	if err := s.Delete(ctx, "titles/a/x.jpg"); err != nil {
		t.Fatalf("delete missing = %v", err)
	}
}

func TestImageStore_RejectsOutsideTitles(t *testing.T) {
	ctx := context.Background()
	media := t.TempDir()
	if err := os.WriteFile(filepath.Join(media, "wesele.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := files.NewImageStore(media)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"x.jpg", "titles/../x.jpg", "/titles/x.jpg", "titles/", "titles/a/../../x.jpg"} {
		if err := s.Put(ctx, name, strings.NewReader("x")); err == nil {
			t.Errorf("Put(%q) accepted", name)
		}
	}
	if err := s.Delete(ctx, "wesele.jpg"); err == nil {
		t.Error("Delete outside titles/ accepted")
	}
	if _, err := os.Stat(filepath.Join(media, "wesele.jpg")); err != nil {
		t.Fatalf("imported file removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(media, "x.jpg")); !os.IsNotExist(err) {
		t.Fatal("file written outside titles/")
	}
}

func TestImageStore_SymlinkEscapeRefused(t *testing.T) {
	media, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(media, "titles")); err != nil {
		t.Fatal(err)
	}
	s, err := files.NewImageStore(media)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), "titles/a/x.jpg", strings.NewReader("x")); err == nil {
		t.Fatal("Put through a symlink leaving the media dir accepted")
	}
}
