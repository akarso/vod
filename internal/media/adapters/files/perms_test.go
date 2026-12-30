package files_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/akarso/vod/internal/media/adapters/files"
)

// modes walks root and checks every directory has dirMode and every regular file fileMode.
func modes(t *testing.T, root string, dirMode, fileMode fs.FileMode) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir() && info.Mode().Perm() != dirMode:
			t.Errorf("%s: %v, want %v", p, info.Mode().Perm(), dirMode)
		case info.Mode().IsRegular() && info.Mode().Perm() != fileMode:
			t.Errorf("%s: %v, want %v", p, info.Mode().Perm(), fileMode)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func strictUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
}

func TestPublishStream_SetsModes(t *testing.T) {
	strictUmask(t)
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// as the encoder does it: the rungs' attempt becomes encoded/<id> (umask 077: 0700)
	rungs, _ := st.NewWork(job, tok2)
	if err := st.Publish(rungs, asset); err != nil {
		t.Fatal(err)
	}
	w, _ := st.NewWork(job, tok)
	write(t, filepath.Join(w, "stream-1", "master.m3u8"), "m")
	write(t, filepath.Join(w, "stream-1", "v360", "1.m4s"), "s")
	for _, p := range []string{filepath.Join(w, "stream-1", "master.m3u8"), filepath.Join(w, "stream-1", "v360", "1.m4s")} {
		_ = os.Chmod(p, 0o600)
	}
	_ = os.Chmod(filepath.Join(w, "stream-1", "v360"), 0o700)
	if err := st.PublishStream(filepath.Join(w, "stream-1"), asset); err != nil {
		t.Fatal(err)
	}
	modes(t, filepath.Join(dir, "encoded", asset, "stream-1"), 0o750, 0o640)
	for _, d := range []string{filepath.Join(dir, "encoded"), filepath.Join(dir, "encoded", asset)} {
		if info, _ := os.Stat(d); info.Mode().Perm() != 0o750 {
			t.Errorf("%s: %v, want 0750 (nginx passes through it)", d, info.Mode().Perm())
		}
	}
}

func TestWriteStreamCheck(t *testing.T) {
	strictUmask(t)
	dir := t.TempDir()
	st, _ := files.NewStorage(dir)
	for range 2 {
		if err := st.WriteStreamCheck(); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "encoded", "_check", "stream", "check.m3u8"))
	if err != nil || string(b) != "#EXTM3U\n#EXT-X-VERSION:3\n" {
		t.Fatalf("check file = %q, %v", b, err)
	}
	modes(t, filepath.Join(dir, "encoded", "_check"), 0o750, 0o640)
	got, err := st.EncodedDirs(t.Context())
	if err != nil || len(got) != 0 {
		t.Fatalf("EncodedDirs = %+v, %v (the check dir is not an asset)", got, err)
	}
}

func TestFixPermissions_S4Layout(t *testing.T) {
	strictUmask(t)
	dir := t.TempDir()
	enc := filepath.Join(dir, "encoded", asset)
	write(t, filepath.Join(enc, "stream", "master.m3u8"), "m")
	write(t, filepath.Join(enc, "v360.mp4"), "rung")
	for _, p := range []string{filepath.Join(enc, "stream", "master.m3u8"), filepath.Join(enc, "v360.mp4")} {
		_ = os.Chmod(p, 0o600)
	}
	for _, p := range []string{enc, filepath.Join(enc, "stream")} {
		_ = os.Chmod(p, 0o700)
	}
	target := filepath.Join(dir, "secret")
	write(t, target, "x")
	_ = os.Chmod(target, 0o600)
	link := filepath.Join(enc, "stream", "link.m3u8")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	fixed, err := files.FixPermissions(dir, os.Getgid())
	if err != nil || fixed == 0 {
		t.Fatalf("FixPermissions = %d, %v", fixed, err)
	}
	modes(t, filepath.Join(dir, "encoded"), 0o750, 0o640)
	for _, p := range []string{enc, filepath.Join(enc, "v360.mp4"), filepath.Join(enc, "stream", "master.m3u8")} {
		info, _ := os.Lstat(p)
		if gid := info.Sys().(*syscall.Stat_t).Gid; int(gid) != os.Getgid() {
			t.Errorf("%s: gid %d", p, gid)
		}
	}
	if info, _ := os.Stat(target); info.Mode().Perm() != 0o600 {
		t.Errorf("symlink target changed: %v", info.Mode().Perm())
	}
	if again, err := files.FixPermissions(dir, os.Getgid()); err != nil || again != 0 {
		t.Fatalf("second run = %d, %v", again, err)
	}
}

// One entry that cannot be fixed (here: a group the user is not in, so chown
// fails) does not stop the rest; the failures are reported.
func TestFixPermissions_ContinuesPastErrors(t *testing.T) {
	if os.Getgid() == 0 || os.Geteuid() == 0 {
		t.Skip("needs a user outside group 0")
	}
	strictUmask(t)
	dir := t.TempDir()
	enc := filepath.Join(dir, "encoded", asset)
	write(t, filepath.Join(enc, "stream", "master.m3u8"), "m")
	write(t, filepath.Join(enc, "stream", "v360", "1.m4s"), "s")
	_, err := files.FixPermissions(dir, 0)
	if err == nil || !strings.Contains(err.Error(), "1.m4s") {
		t.Fatalf("err = %v, want the failed paths", err)
	}
	modes(t, filepath.Join(dir, "encoded"), 0o750, 0o640) // modes fixed everywhere anyway
}

// Only encoded/ is for nginx's group; originals, uploads in progress and
// work in progress are the owner's alone.
func TestNewStorage_PrivateDirs(t *testing.T) {
	dir := t.TempDir()
	if _, err := files.NewStorage(dir); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"originals", "uploads", "work"} {
		if info, _ := os.Stat(filepath.Join(dir, d)); info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, want 0700", d, info.Mode().Perm())
		}
	}
}

// Installs from before S5 have them 0750: fix-permissions tightens them.
func TestFixPermissions_TightensPrivateDirs(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"originals", "uploads", "work", "encoded"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(filepath.Join(dir, d), 0o750)
	}
	fixed, err := files.FixPermissions(dir, os.Getgid())
	if err != nil || fixed < 3 {
		t.Fatalf("FixPermissions = %d, %v", fixed, err)
	}
	for _, d := range []string{"originals", "uploads", "work"} {
		if info, _ := os.Stat(filepath.Join(dir, d)); info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, want 0700", d, info.Mode().Perm())
		}
	}
	if info, _ := os.Stat(filepath.Join(dir, "encoded")); info.Mode().Perm() != 0o750 {
		t.Errorf("encoded: %v, want 0750", info.Mode().Perm())
	}
}

// A recording owned by another user fails on every file: the error names the
// first ones and the count, not thousands of paths.
func TestFixPermissions_CapsListedFailures(t *testing.T) {
	if os.Getgid() == 0 || os.Geteuid() == 0 {
		t.Skip("needs a user outside group 0")
	}
	dir := t.TempDir()
	for i := range 30 {
		write(t, filepath.Join(dir, "encoded", asset, "stream", "v360", fmt.Sprintf("%d.m4s", i)), "s")
	}
	_, err := files.FixPermissions(dir, 0)
	if err == nil {
		t.Fatal("want an error")
	}
	if n := len(strings.Split(err.Error(), "\n")); n > 20 {
		t.Errorf("%d failures listed, want at most 20", n)
	}
	if !strings.Contains(err.Error(), "first 20 listed") {
		t.Errorf("err = %v, want the count of the rest", err)
	}
}

// An operator's setgid on encoded/ (new files get nginx's group) survives a
// publish; a world-listable encoded/ (the README's mkdir, umask 022) does not.
func TestPublish_KeepsSetgid(t *testing.T) {
	strictUmask(t)
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "encoded"), 0o755|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	w, _ := st.NewWork(job, tok)
	if err := st.Publish(w, asset); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(filepath.Join(dir, "encoded"))
	if info.Mode()&os.ModeSetgid == 0 || info.Mode().Perm() != 0o750 {
		t.Errorf("encoded/: %v, want setgid kept and 0750", info.Mode())
	}
}
