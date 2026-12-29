package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

const (
	// WorkDir holds encoding attempts in progress: work/<job_id>-<token>.
	WorkDir = "work"
	// EncodedDir holds finished encodings: encoded/<asset_id>.
	EncodedDir = "encoded"
)

func validID(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

func workName(jobID, token string) (string, error) {
	if !validID(jobID) || !validID(token) {
		return "", fmt.Errorf("storage: refused work id %q-%q", jobID, token)
	}
	return path.Join(WorkDir, jobID+"-"+token), nil
}

func encodedName(assetID string) (string, error) {
	if !validID(assetID) {
		return "", fmt.Errorf("storage: refused asset id %q", assetID)
	}
	return path.Join(EncodedDir, assetID), nil
}

func (s *Storage) abs(name string) string { return filepath.Join(s.dir, filepath.FromSlash(name)) }

// OriginalPath is the absolute path of an original.
func (s *Storage) OriginalPath(key string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	return s.abs(key), nil
}

// NewWork creates the empty directory of one encoding attempt.
func (s *Storage) NewWork(jobID, token string) (string, error) {
	name, err := workName(jobID, token)
	if err != nil {
		return "", err
	}
	if err := s.root.RemoveAll(name); err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	if err := s.root.Mkdir(name, 0o750); err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	return s.abs(name), nil
}

// Publish renames a finished attempt to encoded/<assetID>, replacing an
// earlier encoding of the same asset.
func (s *Storage) Publish(workDir, assetID string) error {
	rel, err := filepath.Rel(s.dir, workDir)
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	rel = filepath.ToSlash(rel)
	if !fs.ValidPath(rel) || path.Dir(rel) != WorkDir {
		return fmt.Errorf("storage: refused work dir %q", workDir)
	}
	dst, err := encodedName(assetID)
	if err != nil {
		return err
	}
	if err := s.root.RemoveAll(dst); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	if err := s.root.Rename(rel, dst); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	return s.passable(dst)
}

// EncodedPath is the absolute path of encoded/<assetID>.
func (s *Storage) EncodedPath(assetID string) (string, error) {
	name, err := encodedName(assetID)
	if err != nil {
		return "", err
	}
	return s.abs(name), nil
}

// PublishStream moves a packaged stream, work/<attempt>/stream, to
// encoded/<assetID>/stream, with directories 0750 and files 0640. An earlier stream is moved aside first and
// removed after the new one is in place.
func (s *Storage) PublishStream(streamDir, assetID string) error {
	rel, err := filepath.Rel(s.dir, streamDir)
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	rel = filepath.ToSlash(rel)
	if !fs.ValidPath(rel) || path.Base(rel) != domain.LegacyStreamDir || path.Dir(path.Dir(rel)) != WorkDir {
		return fmt.Errorf("storage: refused stream dir %q", streamDir)
	}
	enc, err := encodedName(assetID)
	if err != nil {
		return err
	}
	// nginx reads the stream as the group; the packager wrote it with the umask's modes.
	if _, err := setModes(s.root, rel, -1); err != nil {
		return err
	}
	if err := s.passable(enc); err != nil {
		return err
	}
	dst := path.Join(enc, domain.LegacyStreamDir)
	var aside string
	if _, err := s.root.Stat(dst); err == nil {
		for n := 1; ; n++ {
			aside = fmt.Sprintf("%s.old-%d", dst, n)
			if _, err := s.root.Stat(aside); errors.Is(err, fs.ErrNotExist) {
				break
			}
		}
		if err := s.root.Rename(dst, aside); err != nil {
			return fmt.Errorf("storage: %w", err)
		}
	}
	if err := s.root.Rename(rel, dst); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	if aside != "" {
		if err := s.root.RemoveAll(aside); err != nil {
			return fmt.Errorf("storage: %w", err)
		}
	}
	return nil
}

// DeleteOriginal removes an original; a missing one is not an error.
func (s *Storage) DeleteOriginal(key string) error {
	return s.Delete(context.Background(), key)
}

// RemoveWork deletes one attempt's directory.
func (s *Storage) RemoveWork(jobID, token string) error {
	name, err := workName(jobID, token)
	if err != nil {
		return err
	}
	if err := s.root.RemoveAll(name); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	return nil
}

// WorkTokens are the lease tokens of the attempts in work/.
func (s *Storage) WorkTokens() ([]string, error) {
	f, err := s.root.Open(WorkDir)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	var out []string
	for _, e := range entries {
		if n := e.Name(); len(n) == 73 && n[36] == '-' && validID(n[:36]) && validID(n[37:]) {
			out = append(out, n[37:])
		}
	}
	return out, nil
}

// RemoveWorkToken deletes the attempt directories with token.
func (s *Storage) RemoveWorkToken(token string) error {
	if !validID(token) {
		return fmt.Errorf("storage: refused token %q", token)
	}
	f, err := s.root.Open(WorkDir)
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	for _, e := range entries {
		if n := e.Name(); len(n) == 73 && n[37:] == token {
			if err := s.root.RemoveAll(path.Join(WorkDir, n)); err != nil {
				return fmt.Errorf("storage: %w", err)
			}
		}
	}
	return nil
}

// DeleteEncoded removes an asset's encoding; a missing one is not an error.
func (s *Storage) DeleteEncoded(assetID string) error {
	name, err := encodedName(assetID)
	if err != nil {
		return err
	}
	if err := s.root.RemoveAll(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("storage: %w", err)
	}
	return nil
}

// Free is the space an unprivileged user may still write in the storage dir.
func (s *Storage) Free() (int64, error) { return FreeBytes(s.dir) }

// EncodedDirs lists encoded/: Key is the asset id.
func (s *Storage) EncodedDirs(context.Context) ([]app.StoredFile, error) {
	f, err := s.root.Open(EncodedDir)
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
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, app.StoredFile{Key: e.Name(), ModTime: info.ModTime()})
	}
	return out, nil
}

// ThumbPath is the absolute path of an asset's thumbnail (it may not exist).
func (s *Storage) ThumbPath(assetID string) (string, error) {
	name, err := encodedName(assetID)
	if err != nil {
		return "", err
	}
	return s.abs(path.Join(name, "thumb.jpg")), nil
}

// passable gives encoded/ and the asset's directory 0750, whatever the umask
// or a mkdir made them: nginx (the group) passes through them to the stream,
// others may not list recording ids. An operator's setgid or sticky bit stays.
// The encoder calls it (Publish, PublishStream); serve sets modes only on its
// check file.
func (s *Storage) passable(assetDir string) error {
	const special = fs.ModeSetgid | fs.ModeSticky
	for _, d := range []string{EncodedDir, assetDir} {
		info, err := s.root.Stat(d)
		if err != nil {
			return fmt.Errorf("storage: %w", err)
		}
		want := info.Mode()&special | streamDirMode
		if info.Mode()&(fs.ModePerm|special) == want {
			continue
		}
		if err := s.root.Chmod(d, want); err != nil {
			return fmt.Errorf("storage: %w", err)
		}
	}
	return nil
}
