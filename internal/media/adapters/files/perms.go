package files

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/akarso/vod/internal/media/domain"
)

// Modes of what nginx serves from encoded/: readable by the group (nginx's),
// nothing for others.
const (
	streamDirMode  fs.FileMode = 0o750
	streamFileMode fs.FileMode = 0o640
)

// PrivateDirs are the owner's alone (0700): nginx's group passes through
// storage_dir to encoded/ only, never to the originals or uploads.
var PrivateDirs = []string{UploadsDir, strings.TrimSuffix(originals, "/"), WorkDir}

const privateDirMode fs.FileMode = 0o700

// maxListed caps the failures an error names (a recording owned by another
// user would otherwise list thousands of files).
const maxListed = 20

// CheckDir holds the file vod doctor fetches through nginx; not an asset id,
// so EncodedDirs and the sweep skip it.
const CheckDir = "_check"

// setModes gives every directory under name streamDirMode and every regular
// file streamFileMode (and the group gid, if gid >= 0). Symlinks are skipped.
// An entry that cannot be fixed (or vanished mid-walk) does not stop the
// rest: it returns how many entries it changed and every failure.
func setModes(root *os.Root, name string, gid int) (int, error) {
	fixed := 0
	var errs []error
	fail := func(p string, err error) {
		if !errors.Is(err, fs.ErrNotExist) { // the sweep or the encoder removed it meanwhile
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
		}
	}
	walkErr := fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == name && d == nil {
				return err // the start itself is unreadable
			}
			fail(p, err)
			return nil
		}
		var want fs.FileMode
		switch {
		case d.IsDir():
			want = streamDirMode
		case d.Type().IsRegular():
			want = streamFileMode
		default:
			return nil
		}
		info, err := root.Lstat(p)
		if err != nil {
			fail(p, err)
			return nil
		}
		changed := false
		if info.Mode().Perm() != want {
			if err := root.Chmod(p, want); err != nil {
				fail(p, err)
			} else {
				changed = true
			}
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && gid >= 0 && int(st.Gid) != gid {
			if err := root.Lchown(p, -1, gid); err != nil {
				fail(p, err)
			} else {
				changed = true
			}
		}
		if changed {
			fixed++
		}
		return nil
	})
	if walkErr != nil {
		errs = append(errs, walkErr)
	}
	if len(errs) > 0 {
		shown := errs[:min(len(errs), maxListed)]
		more := ""
		if len(errs) > maxListed {
			more = fmt.Sprintf(" (first %d listed)", maxListed)
		}
		return fixed, fmt.Errorf("storage: %d entries not fixed%s: %w", len(errs), more, errors.Join(shown...))
	}
	return fixed, nil
}

// WriteStreamCheck writes encoded/_check/stream/check.m3u8, the file vod
// doctor fetches through nginx to check the secret and the mount.
func (s *Storage) WriteStreamCheck() error {
	dir := path.Join(EncodedDir, CheckDir, domain.LegacyStreamDir)
	if err := s.root.MkdirAll(dir, streamDirMode); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	if err := s.root.WriteFile(path.Join(dir, "check.m3u8"), []byte("#EXTM3U\n#EXT-X-VERSION:3\n"), streamFileMode); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	_, err := setModes(s.root, path.Join(EncodedDir, CheckDir), -1)
	return err
}

// FixPermissions gives everything in storageDir/encoded the modes nginx
// needs (directories 0750, files 0640) and the group gid, and makes the
// PrivateDirs 0700; for storage set up before streams were served. It
// returns how many entries it changed.
func FixPermissions(storageDir string, gid int) (int, error) {
	root, err := os.OpenRoot(storageDir)
	if err != nil {
		return 0, fmt.Errorf("storage: %w", err)
	}
	defer func() { _ = root.Close() }()
	fixed := 0
	var errs []error
	for _, d := range PrivateDirs { // from before S5: 0750
		info, err := root.Lstat(d)
		if err != nil || !info.IsDir() || info.Mode().Perm() == privateDirMode {
			continue
		}
		if err := root.Chmod(d, privateDirMode); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d, err))
			continue
		}
		fixed++
	}
	if _, err := root.Lstat(EncodedDir); err == nil {
		n, err := setModes(root, EncodedDir, gid)
		fixed += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return fixed, errors.Join(errs...)
}
