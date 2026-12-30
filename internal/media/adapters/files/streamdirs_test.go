package files_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/adapters/files"
)

func inode(t *testing.T, p string) (ino uint64, nlink uint64) {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return st.Ino, uint64(st.Nlink)
}

// newVersion builds work/<job>-<tok>/<dir> with the given files.
func newVersion(t *testing.T, st *files.Storage, token, dir string, body map[string]string) string {
	t.Helper()
	w, err := st.NewWork(job, token)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(w, dir)
	for name, b := range body {
		write(t, filepath.Join(out, name), b)
	}
	return out
}

func TestPublishStream_Versioned(t *testing.T) {
	strictUmask(t)
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "encoded", asset, "v360.mp4"), "rung") // the encoding is published first
	src := newVersion(t, st, tok, "stream-1", map[string]string{"master.m3u8": "m", "v360/1.m4s": "s"})
	if err := st.PublishStream(src, asset); err != nil {
		t.Fatal(err)
	}
	modes(t, filepath.Join(dir, "encoded", asset, "stream-1"), 0o750, 0o640)
	again := newVersion(t, st, tok2, "stream-1", map[string]string{"master.m3u8": "other"})
	if err := st.PublishStream(again, asset); err == nil {
		t.Fatal("publishing stream-1 twice = nil, want a refusal (never overwrite)")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "encoded", asset, "stream-1", "master.m3u8")); string(b) != "m" {
		t.Fatalf("published file overwritten: %q", b)
	}
	for _, bad := range []string{"stream-01", "stream.old-1", "v360"} {
		if err := st.PublishStream(newVersion(t, st, tok2, bad, map[string]string{"a": "a"}), asset); err == nil {
			t.Errorf("PublishStream(%s) = nil", bad)
		}
	}
}

// Every packaging publishes a reserved stream-<n>: the legacy name, which
// would replace the stream viewers watch, is refused and nothing moves.
func TestPublishStream_RefusesLegacySource(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := st.EncodedPath(asset)
	if err != nil || enc != filepath.Join(dir, "encoded", asset) {
		t.Fatalf("EncodedPath = %q, %v", enc, err)
	}
	write(t, filepath.Join(enc, "v360.mp4"), "rung")
	write(t, filepath.Join(enc, "stream", "master.m3u8"), "watched")
	src := newVersion(t, st, tok, "stream", map[string]string{"master.m3u8": "new"})
	if err := st.PublishStream(src, asset); err == nil {
		t.Fatal("PublishStream(stream) = nil")
	}
	if b, _ := os.ReadFile(filepath.Join(enc, "stream", "master.m3u8")); string(b) != "watched" {
		t.Fatalf("watched stream = %q", b)
	}
	if !exists(filepath.Join(src, "master.m3u8")) {
		t.Fatal("source moved")
	}
}

// layout: encoded/<asset>/stream (current) and work/<job>-<tok>/stream-1 (new)
func linkSetup(t *testing.T, cur, next map[string]string) (dir string, st *files.Storage, src string) {
	t.Helper()
	dir = t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range cur {
		write(t, filepath.Join(dir, "encoded", asset, "stream", name), b)
	}
	return dir, st, newVersion(t, st, tok, "stream-1", next)
}

func TestLinkUnchanged(t *testing.T) {
	dir, st, src := linkSetup(t,
		map[string]string{"v360/1.m4s": "XXXX", "v360/2.m4s": "YYYY", "text-pl/1.vtt": "Z"},
		map[string]string{"v360/1.m4s": "XXXX", "v360/2.m4s": "YYYy", "text-pl/1.vtt": "Z2", "master.m3u8": "m"})
	calls := 0
	saved, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() { calls++ })
	if err != nil {
		t.Fatal(err)
	}
	if saved != 4 {
		t.Errorf("saved = %d, want 4 (only v360/1.m4s)", saved)
	}
	if calls < 4 {
		t.Errorf("progress called %d times, want at least once per file", calls)
	}
	curIno, _ := inode(t, filepath.Join(dir, "encoded", asset, "stream", "v360", "1.m4s"))
	if ino, n := inode(t, filepath.Join(src, "v360", "1.m4s")); ino != curIno || n != 2 {
		t.Errorf("v360/1.m4s: inode %d links %d, want the current file's (%d) with 2 links", ino, n, curIno)
	}
	for _, f := range []string{"v360/2.m4s", "text-pl/1.vtt", "master.m3u8"} {
		if _, n := inode(t, filepath.Join(src, f)); n != 1 {
			t.Errorf("%s: %d links, want its own copy", f, n)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(src, "v360", "2.m4s")); string(b) != "YYYy" {
		t.Errorf("v360/2.m4s = %q", b)
	}
}

// Files past the 1 MiB comparison block: a difference in a later block, a
// size that is an exact multiple of the block, a current file that is
// longer. Only identical files are linked.
func TestLinkUnchanged_LargeFiles(t *testing.T) {
	const mib = 1 << 20
	big := strings.Repeat("a", 3*mib+17)
	later := big[:2*mib+5] + "b" + big[2*mib+6:] // differs only in the third block
	exact := strings.Repeat("e", 2*mib)
	exactOther := exact[:2*mib-1] + "f" // differs in the last byte of the last block
	dir, st, src := linkSetup(t,
		map[string]string{"same.m4s": big, "later.m4s": big, "exact.m4s": exact, "exact2.m4s": exact, "longer.m4s": big + "x"},
		map[string]string{"same.m4s": big, "later.m4s": later, "exact.m4s": exact, "exact2.m4s": exactOther, "longer.m4s": big})
	saved, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() {})
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(len(big) + len(exact)); saved != want {
		t.Errorf("saved = %d, want %d (same.m4s and exact.m4s)", saved, want)
	}
	for f, linked := range map[string]bool{"same.m4s": true, "exact.m4s": true, "later.m4s": false, "exact2.m4s": false, "longer.m4s": false} {
		curIno, _ := inode(t, filepath.Join(dir, "encoded", asset, "stream", f))
		ino, _ := inode(t, filepath.Join(src, f))
		if (ino == curIno) != linked {
			t.Errorf("%s: linked %v, want %v", f, ino == curIno, linked)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(src, "later.m4s")); string(b) != later {
		t.Error("later.m4s lost its own bytes")
	}
}

func TestLinkUnchanged_NoCurrent(t *testing.T) {
	_, st, src := linkSetup(t, nil, map[string]string{"a.m4s": "A"})
	for _, cur := range []string{"", "..", "stream-01"} {
		if saved, err := st.LinkUnchanged(context.Background(), src, asset, cur, func() {}); err != nil || saved != 0 {
			t.Errorf("current %q: %d, %v", cur, saved, err)
		}
	}
}

func TestLinkUnchanged_Cancelled(t *testing.T) {
	_, st, src := linkSetup(t, map[string]string{"a.m4s": "A", "b.m4s": "B"}, map[string]string{"a.m4s": "A", "b.m4s": "B"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := st.LinkUnchanged(ctx, src, asset, "stream", func() {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for _, f := range []string{"a.m4s", "b.m4s"} {
		if b, err := os.ReadFile(filepath.Join(src, f)); err != nil || len(b) != 1 {
			t.Errorf("%s incomplete after cancel: %q, %v", f, b, err)
		}
	}
}

func TestLinkUnchanged_LeftoverTemp(t *testing.T) {
	_, st, src := linkSetup(t, map[string]string{"a.m4s": "A"}, map[string]string{"a.m4s": "A", ".a.m4s.link": "junk"})
	if saved, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() {}); err != nil || saved != 1 {
		t.Fatalf("= %d, %v", saved, err)
	}
	if _, err := os.Stat(filepath.Join(src, ".a.m4s.link")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary name left behind: %v", err)
	}
}

// A symlink in the current directory is neither read nor linked to.
func TestLinkUnchanged_SymlinkInCurrentIgnored(t *testing.T) {
	dir, st, src := linkSetup(t, nil, map[string]string{"a.m4s": "SECRET"})
	write(t, filepath.Join(dir, "secret"), "SECRET")
	if err := os.MkdirAll(filepath.Join(dir, "encoded", asset, "stream"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "secret"), filepath.Join(dir, "encoded", asset, "stream", "a.m4s")); err != nil {
		t.Fatal(err)
	}
	if saved, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() {}); err != nil || saved != 0 {
		t.Fatalf("= %d, %v; want nothing linked", saved, err)
	}
	if _, n := inode(t, filepath.Join(src, "a.m4s")); n != 1 {
		t.Error("linked through a symlink")
	}
}

// A filesystem that refuses links (EPERM, EXDEV): the copy stays.
func TestLinkUnchanged_LinkFails(t *testing.T) {
	_, st, src := linkSetup(t, map[string]string{"a.m4s": "A"}, map[string]string{"a.m4s": "A"})
	defer files.SetLinkFile(func(*os.Root, string, string) error { return syscall.EPERM })()
	if saved, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() {}); err != nil || saved != 0 {
		t.Fatalf("= %d, %v; want a copy and no error", saved, err)
	}
	if b, _ := os.ReadFile(filepath.Join(src, "a.m4s")); string(b) != "A" {
		t.Errorf("a.m4s = %q", b)
	}
}

func TestDeleteStreamDir_KeepsLinkedFiles(t *testing.T) {
	dir, st, src := linkSetup(t, map[string]string{"a.m4s": "A"}, map[string]string{"a.m4s": "A"})
	if _, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() {}); err != nil {
		t.Fatal(err)
	}
	if err := st.PublishStream(src, asset); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteStreamDir(asset, "stream"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "encoded", asset, "stream-1", "a.m4s")
	if b, _ := os.ReadFile(p); string(b) != "A" {
		t.Fatalf("a.m4s = %q", b)
	}
	if _, n := inode(t, p); n != 1 {
		t.Errorf("links = %d, want 1", n)
	}
	if err := st.DeleteStreamDir(asset, "stream"); err != nil {
		t.Errorf("deleting a missing version = %v", err)
	}
}

func TestDeleteStreamDir_RefusesBadName(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "encoded", asset, "v360.mp4"), "rung")
	write(t, filepath.Join(dir, "encoded", "55555555-5555-5555-5555-555555555555", "stream", "a"), "other")
	for _, bad := range []string{"..", "stream-01", "x", "v360.mp4", "", "../55555555-5555-5555-5555-555555555555"} {
		if err := st.DeleteStreamDir(asset, bad); err == nil {
			t.Errorf("DeleteStreamDir(%q) = nil", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "encoded", asset, "v360.mp4")); err != nil {
		t.Error("rung deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, "encoded", "55555555-5555-5555-5555-555555555555", "stream", "a")); err != nil {
		t.Error("sibling recording deleted")
	}
}

func TestFixPermissions_LinkedTree(t *testing.T) {
	dir, st, src := linkSetup(t, map[string]string{"a.m4s": "A"}, map[string]string{"a.m4s": "A"})
	if _, err := st.LinkUnchanged(context.Background(), src, asset, "stream", func() {}); err != nil {
		t.Fatal(err)
	}
	if err := st.PublishStream(src, asset); err != nil {
		t.Fatal(err)
	}
	if _, err := files.FixPermissions(dir, -1); err != nil && !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatal(err)
	}
	modes(t, filepath.Join(dir, "encoded"), 0o750, 0o640)
	for _, d := range []string{"stream", "stream-1"} {
		if b, _ := os.ReadFile(filepath.Join(dir, "encoded", asset, d, "a.m4s")); string(b) != "A" {
			t.Errorf("%s/a.m4s = %q", d, b)
		}
	}
}

// A replaced recording keeps only its stream directories: the rungs are
// not served and it is never packaged again.
func TestDeleteRenditions(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	enc := filepath.Join(dir, "encoded", asset)
	for _, f := range []string{"v1080.mp4", "audio.mp4", "thumb.jpg", "stream/master.m3u8", "stream-1/v360/1.m4s"} {
		write(t, filepath.Join(enc, f), "x")
	}
	if err := st.DeleteRenditions(asset); err != nil {
		t.Fatal(err)
	}
	for f, kept := range map[string]bool{"v1080.mp4": false, "audio.mp4": false, "thumb.jpg": false, "stream/master.m3u8": true, "stream-1/v360/1.m4s": true} {
		if exists(filepath.Join(enc, f)) != kept {
			t.Errorf("%s: kept %v, want %v", f, !kept, kept)
		}
	}
	if err := st.DeleteRenditions("00000000-0000-0000-0000-00000000dead"); err != nil {
		t.Errorf("missing asset: %v", err)
	}
	if err := st.DeleteRenditions("../x"); err == nil {
		t.Error("bad id accepted")
	}
}

// After a subtitle repack the retired version shares its segments with
// the current one: deleting it frees only what nothing else links.
func TestHeldBytes_SharedWithCurrentNotCounted(t *testing.T) {
	dir := t.TempDir()
	cur, old := filepath.Join(dir, "stream-2"), filepath.Join(dir, "stream-1")
	write(t, filepath.Join(old, "1.m4s"), "segment")
	write(t, filepath.Join(old, "master.m3u8"), "abc")
	if err := os.MkdirAll(cur, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(old, "1.m4s"), filepath.Join(cur, "1.m4s")); err != nil {
		t.Fatal(err)
	}
	n, err := files.HeldBytes([]string{old})
	if err != nil || n != 3 {
		t.Fatalf("HeldBytes = %d, %v; want 3 (master only)", n, err)
	}
}

func TestHeldBytes_FullyHeldCountedOnce(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a", "stream-1"), filepath.Join(dir, "a", "stream-2")
	write(t, filepath.Join(a, "1.m4s"), "12345")
	if err := os.MkdirAll(b, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(a, "1.m4s"), filepath.Join(b, "1.m4s")); err != nil {
		t.Fatal(err)
	}
	n, err := files.HeldBytes([]string{a, b, filepath.Join(dir, "missing")})
	if err != nil || n != 5 {
		t.Fatalf("HeldBytes = %d, %v; want 5", n, err)
	}
}

// The sweep sees an asset's stream directories, stale ones included, with
// their dates; rungs and stray names are not stream directories.
func TestStreamDirs(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	enc := filepath.Join(dir, "encoded", asset)
	for _, f := range []string{"v1080.mp4", "stream/master.m3u8", "stream-1/1.m4s", "stream.old-3/1.m4s", "stream-x/1.m4s", "work/1"} {
		write(t, filepath.Join(enc, f), "x")
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(enc, "stream-1"), at, at); err != nil {
		t.Fatal(err)
	}
	got, err := st.StreamDirs(asset)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]time.Time{}
	for _, f := range got {
		names[f.Key] = f.ModTime
	}
	if len(names) != 3 || !names["stream-1"].Equal(at) || names["stream"].IsZero() || names["stream.old-3"].IsZero() {
		t.Fatalf("StreamDirs = %v", got)
	}
	if got, err := st.StreamDirs("00000000-0000-0000-0000-00000000dead"); err != nil || len(got) != 0 {
		t.Fatalf("missing asset: %v, %v", got, err)
	}
	if _, err := st.StreamDirs("../x"); err == nil {
		t.Fatal("bad id accepted")
	}
}
