// Package files stores catalog images uploaded in the admin panel on the local disk.
package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// prefix is the only part of the media dir the panel writes or deletes in.
const prefix = "titles/"

// ImageStore implements app.ImageStore under a media dir. All access goes through
// os.Root, so symlinks cannot lead outside it.
type ImageStore struct{ root *os.Root }

func NewImageStore(mediaDir string) (*ImageStore, error) {
	root, err := os.OpenRoot(mediaDir)
	if err != nil {
		return nil, fmt.Errorf("image store: %w", err)
	}
	return &ImageStore{root: root}, nil
}

func checkName(name string) error {
	if !fs.ValidPath(name) || !strings.HasPrefix(name, prefix) || len(name) == len(prefix) || path.Clean(name) != name {
		return fmt.Errorf("image store: refused path %q", name)
	}
	return nil
}

// Put writes r to name atomically (temp file, then rename).
func (s *ImageStore) Put(_ context.Context, name string, r io.Reader) (err error) {
	if err := checkName(name); err != nil {
		return err
	}
	if err := s.root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return fmt.Errorf("image store: %w", err)
	}
	tmp := name + ".tmp"
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("image store: %w", err)
	}
	defer func() {
		if err != nil {
			_ = s.root.Remove(tmp)
		}
	}()
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return fmt.Errorf("image store: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("image store: %w", err)
	}
	if err := s.root.Rename(tmp, name); err != nil {
		return fmt.Errorf("image store: %w", err)
	}
	return nil
}

// Delete removes name; a missing file is not an error.
func (s *ImageStore) Delete(_ context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if err := s.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("image store: %w", err)
	}
	return nil
}
