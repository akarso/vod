// Package files keeps uploaded recordings on the local disk, under the
// storage dir: uploads/ holds tus uploads in progress, originals/ the
// finished ones, work/ encoding attempts in progress and encoded/ their
// results. Nothing here is under media_dir, so nginx never serves it.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akarso/vod/internal/media/app"
)

const (
	// UploadsDir is where tus keeps uploads in progress.
	UploadsDir = "uploads"
	originals  = "originals/"
)

// Storage implements app.Storage. All access goes through os.Root, so
// symlinks cannot lead outside the storage dir.
type Storage struct {
	dir  string
	root *os.Root
}

// NewStorage opens dir and creates uploads/ and originals/ in it.
func NewStorage(dir string) (*Storage, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	for _, d := range PrivateDirs {
		if err := root.MkdirAll(d, privateDirMode); err != nil {
			return nil, fmt.Errorf("storage: %w", err)
		}
	}
	if err := root.MkdirAll(EncodedDir, streamDirMode); err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	return &Storage{dir: abs, root: root}, nil
}

func checkKey(key string) error {
	if !fs.ValidPath(key) || !strings.HasPrefix(key, originals) || len(key) == len(originals) ||
		path.Clean(key) != key || strings.Contains(key[len(originals):], "/") {
		return fmt.Errorf("storage: refused key %q", key)
	}
	return nil
}

// relUpload turns an absolute path of a file in uploads/ into its name
// inside the root.
func (s *Storage) relUpload(src string) (string, error) {
	abs, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(s.dir, abs)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if !fs.ValidPath(rel) || path.Dir(rel) != UploadsDir {
		return "", fmt.Errorf("storage: refused source %q", src)
	}
	return rel, nil
}

// Adopt moves a finished upload to key. When the upload is gone and key
// exists, it was adopted before and Adopt returns nil.
func (s *Storage) Adopt(_ context.Context, srcPath, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	src, err := s.relUpload(srcPath)
	if err != nil {
		return err
	}
	err = s.root.Rename(src, key)
	if errors.Is(err, fs.ErrNotExist) {
		if _, serr := s.root.Stat(key); serr == nil {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	return nil
}

// Delete removes key; a missing file is not an error.
// Link makes dstKey a hard link of srcKey (no copy, no space) and gives it
// the current time, so the orphan sweep does not take the new key for an
// old one before its asset row exists. The two keys share one file: the
// source's time changes too, which does not matter (it is a known key).
func (s *Storage) Link(_ context.Context, srcKey, dstKey string) error {
	if err := errors.Join(checkKey(srcKey), checkKey(dstKey)); err != nil {
		return err
	}
	if err := s.root.Link(srcKey, dstKey); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	now := time.Now()
	if err := s.root.Chtimes(dstKey, now, now); err != nil {
		_ = s.root.Remove(dstKey)
		return fmt.Errorf("storage: %w", err)
	}
	return nil
}

func (s *Storage) Delete(_ context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	if err := s.root.Remove(key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("storage: %w", err)
	}
	return nil
}

// List returns the files in originals/; no other prefix is listed.
func (s *Storage) List(_ context.Context, prefix string) ([]app.StoredFile, error) {
	if prefix != originals {
		return nil, fmt.Errorf("storage: refused prefix %q", prefix)
	}
	f, err := s.root.Open(strings.TrimSuffix(originals, "/"))
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	var out []app.StoredFile
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // removed meanwhile
		}
		out = append(out, app.StoredFile{Key: originals + e.Name(), ModTime: info.ModTime()})
	}
	return out, nil
}

// FreeBytes is the space an unprivileged user may still write in dir.
func FreeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("free space %s: %w", dir, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// SweepUploads deletes uploads in progress that have not changed for
// olderThan: the data file <id> with its <id>.info, or a lone <id>.info.
// It returns how many uploads it removed.
func SweepUploads(uploadsDir string, olderThan time.Duration, now time.Time) (int, error) {
	entries, err := os.ReadDir(uploadsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("sweep uploads: %w", err)
	}
	last := map[string]time.Time{} // upload id → mtime that counts
	hasData := map[string]bool{}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if strings.HasSuffix(e.Name(), ".lock") || strings.HasSuffix(e.Name(), ".stop") {
			continue // tus lock files, not uploads; a held lock must stay
		}
		id, isInfo := strings.CutSuffix(e.Name(), ".info")
		switch {
		case !isInfo:
			hasData[id] = true
			last[id] = info.ModTime()
		case !hasData[id]:
			if _, seen := last[id]; !seen {
				last[id] = info.ModTime()
			}
		}
	}
	cutoff := now.Add(-olderThan)
	removed := 0
	for id, m := range last {
		if m.After(cutoff) {
			continue
		}
		for _, name := range []string{id, id + ".info"} {
			if err := os.Remove(filepath.Join(uploadsDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return removed, fmt.Errorf("sweep uploads: %w", err)
			}
		}
		removed++
	}
	return removed, nil
}

// PendingActive: an upload in progress whose data has not changed for this
// long no longer reserves space (it is paused or abandoned; the sweep removes
// it after a week). Otherwise a forgotten 150 GB upload would refuse new ones
// for a week while df shows the space free.
const PendingActive = 24 * time.Hour

// PendingBytes is what uploads in progress under uploadsDir have announced
// but not sent yet: the space they will still take. A new upload's free-space
// check subtracts it, so two large uploads cannot both count the same free
// space. An upload without its data file is skipped: a save moved it to
// originals/ (its bytes are on disk already). An unreadable .info is an error,
// not zero, so the check fails closed.
func PendingBytes(uploadsDir string, now time.Time) (int64, error) {
	entries, err := os.ReadDir(uploadsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("pending uploads: %w", err)
	}
	var total int64
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".info")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		data, err := os.Stat(filepath.Join(uploadsDir, id))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("pending uploads: %w", err)
		}
		if now.Sub(data.ModTime()) > PendingActive {
			continue
		}
		b, err := os.ReadFile(filepath.Join(uploadsDir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue // finished meanwhile
		}
		if err != nil {
			return 0, fmt.Errorf("pending uploads: %w", err)
		}
		var info struct {
			Size           int64
			SizeIsDeferred bool
		}
		if err := json.Unmarshal(b, &info); err != nil {
			return 0, fmt.Errorf("pending uploads: %s: %w", e.Name(), err)
		}
		if !info.SizeIsDeferred && info.Size > data.Size() {
			total += info.Size - data.Size()
		}
	}
	return total, nil
}

// HeldBytes is what deleting the given directories (absolute paths) would
// free: an inode counts, once, only when all its links lie inside them. A
// missing path is skipped.
func HeldBytes(paths []string) (int64, error) {
	type ino struct{ dev, n uint64 }
	seen := map[ino]int{}
	size := map[ino]int64{}
	nlink := map[ino]uint64{}
	for _, root := range paths {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return fmt.Errorf("storage: no inode for %s", p)
			}
			k := ino{uint64(st.Dev), st.Ino}
			seen[k]++
			size[k], nlink[k] = info.Size(), uint64(st.Nlink)
			return nil
		})
		if err != nil {
			return 0, fmt.Errorf("storage: %w", err)
		}
	}
	var n int64
	for k, c := range seen {
		if uint64(c) >= nlink[k] {
			n += size[k]
		}
	}
	return n, nil
}
