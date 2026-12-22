package files_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/adapters/files"
)

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestStorage_AdoptListDelete(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	src := filepath.Join(dir, "uploads", "x")
	write(t, src, "film")
	if err := st.Adopt(ctx, src, "originals/a.mp4"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "originals", "a.mp4")); err != nil || string(b) != "film" {
		t.Fatalf("original = %q, %v", b, err)
	}
	if exists(src) {
		t.Fatal("source still in uploads/")
	}
	if err := st.Adopt(ctx, src, "originals/a.mp4"); err != nil {
		t.Fatalf("second Adopt: %v", err)
	}
	if err := st.Adopt(ctx, filepath.Join(dir, "uploads", "gone"), "originals/b.mp4"); err == nil {
		t.Fatal("Adopt of a missing source with no original must fail")
	}
	got, err := st.List(ctx, "originals/")
	if err != nil || len(got) != 1 || got[0].Key != "originals/a.mp4" || got[0].ModTime.IsZero() {
		t.Fatalf("List = %+v, %v", got, err)
	}
	for i := range 2 {
		if err := st.Delete(ctx, "originals/a.mp4"); err != nil {
			t.Fatalf("Delete %d: %v", i, err)
		}
	}
	if exists(filepath.Join(dir, "originals", "a.mp4")) {
		t.Fatal("not deleted")
	}
}

func TestStorage_RefusesOutside(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "x")
	write(t, outside, "x")
	inUploads := filepath.Join(dir, "uploads", "y")
	write(t, inUploads, "y")
	if err := st.Adopt(ctx, outside, "originals/a.mp4"); err == nil {
		t.Fatal("source outside uploads/ accepted")
	}
	if err := st.Adopt(ctx, filepath.Join(dir, "uploads", "..", "uploads", "..", "z"), "originals/a.mp4"); err == nil {
		t.Fatal("source escaping uploads/ accepted")
	}
	for _, key := range []string{"../x", "media/x", "originals/../x", "originals/", "uploads/y"} {
		if err := st.Adopt(ctx, inUploads, key); err == nil {
			t.Errorf("key %q accepted", key)
		}
		if err := st.Delete(ctx, key); err == nil {
			t.Errorf("Delete(%q) accepted", key)
		}
	}
	if !exists(inUploads) || !exists(outside) {
		t.Fatal("refused Adopt moved a file")
	}
	if _, err := st.List(ctx, "uploads/"); err == nil {
		t.Fatal("List outside originals/ accepted")
	}
}

func TestFreeBytes(t *testing.T) {
	n, err := files.FreeBytes(t.TempDir())
	if err != nil || n <= 0 {
		t.Fatalf("FreeBytes = %d, %v", n, err)
	}
}

func TestSweepUploads(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour)
	week := 7 * 24 * time.Hour
	at := func(name string, m time.Time) {
		p := filepath.Join(dir, name)
		write(t, p, "x")
		if err := os.Chtimes(p, m, m); err != nil {
			t.Fatal(err)
		}
	}
	at("stale", old)
	at("stale.info", old)
	at("fresh", now.Add(-time.Hour))
	at("fresh.info", old) // the .info is written once; the data file is what moves
	at("orphan.info", old)
	at("young.info", now)
	n, err := files.SweepUploads(dir, week, now)
	if err != nil || n != 2 {
		t.Fatalf("SweepUploads = %d, %v", n, err)
	}
	for name, want := range map[string]bool{
		"stale": false, "stale.info": false, "orphan.info": false,
		"fresh": true, "fresh.info": true, "young.info": true,
	} {
		if exists(filepath.Join(dir, name)) != want {
			t.Errorf("%s exists = %v, want %v", name, !want, want)
		}
	}
	if n, err := files.SweepUploads(filepath.Join(dir, "missing"), week, now); err != nil || n != 0 {
		t.Fatalf("missing dir: %d, %v", n, err)
	}
}

// Two big uploads started side by side must not both count the same free space.
func TestPendingBytes(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.info"), `{"ID":"a","Size":1000,"Storage":{"Path":"`+filepath.Join(dir, "a")+`"}}`)
	write(t, filepath.Join(dir, "a"), strings.Repeat("x", 400))
	write(t, filepath.Join(dir, "b.info"), `{"ID":"b","Size":300,"Storage":{"Path":"`+filepath.Join(dir, "b")+`"}}`) // created, nothing sent yet
	write(t, filepath.Join(dir, "c.info"), `{"ID":"c","Size":0,"SizeIsDeferred":true}`)
	write(t, filepath.Join(dir, "d.info"), `not json`)
	n, err := files.PendingBytes(dir)
	if err != nil || n != 600+300 {
		t.Fatalf("PendingBytes = %d, %v; want 900", n, err)
	}
	if n, err := files.PendingBytes(filepath.Join(dir, "missing")); err != nil || n != 0 {
		t.Fatalf("missing dir: %d, %v", n, err)
	}
}
