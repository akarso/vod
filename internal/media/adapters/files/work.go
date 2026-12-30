package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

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

// workStream checks that streamDir is a stream version under work/<attempt>
// and returns it relative to the storage root.
func (s *Storage) workStream(streamDir string) (string, error) {
	rel, err := filepath.Rel(s.dir, streamDir)
	if err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	rel = filepath.ToSlash(rel)
	base := path.Base(rel)
	if !fs.ValidPath(rel) || !domain.ValidStreamDir(base) || base == domain.LegacyStreamDir || path.Dir(path.Dir(rel)) != WorkDir {
		return "", fmt.Errorf("storage: refused stream dir %q", streamDir)
	}
	return rel, nil
}

// PublishStream moves a packaged stream version, work/<attempt>/stream-<n>,
// to encoded/<assetID>/stream-<n>, with directories 0750 and files 0640.
// A version is never published over an existing one, and the legacy
// stream directory is never published: viewers may be watching it.
func (s *Storage) PublishStream(streamDir, assetID string) error {
	rel, err := s.workStream(streamDir)
	if err != nil {
		return err
	}
	enc, err := encodedName(assetID)
	if err != nil {
		return err
	}
	dir := path.Base(rel)
	// nginx reads the stream as the group; the packager wrote it with the umask's modes.
	if _, err := setModes(s.root, rel, -1); err != nil {
		return err
	}
	if err := s.passable(enc); err != nil {
		return err
	}
	dst := path.Join(enc, dir)
	if _, err := s.root.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("storage: %s already published", dst)
	}
	if err := s.root.Rename(rel, dst); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	return nil
}

// linkFile makes a hard link inside the storage root (a test replaces it).
var linkFile = func(r *os.Root, oldname, newname string) error { return r.Link(oldname, newname) }

// compareBlock is how much of each file is compared at a time.
const compareBlock = 1 << 20

// linkProgressBytes: progress is reported at least this often while comparing.
const linkProgressBytes = 256 << 20

// LinkUnchanged replaces each file of a new stream version that is byte for
// byte the file at the same path in the asset's current version with a
// hard link to it, and returns the bytes saved. Only regular files are
// compared (a symlink in the current version is never followed). A file
// that cannot be linked stays a copy. progress is called after every file
// and while long comparisons run; ctx stops the work between blocks.
func (s *Storage) LinkUnchanged(ctx context.Context, streamDir, assetID, current string, progress func()) (int64, error) {
	if current == "" || !domain.ValidStreamDir(current) {
		return 0, nil
	}
	rel, err := s.workStream(streamDir)
	if err != nil {
		return 0, err
	}
	enc, err := encodedName(assetID)
	if err != nil {
		return 0, err
	}
	cur := path.Join(enc, current)
	var saved int64
	ba, bo := make([]byte, compareBlock), make([]byte, compareBlock)
	err = fs.WalkDir(s.root.FS(), rel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() || strings.HasSuffix(d.Name(), ".link") && strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		sub := strings.TrimPrefix(p, rel+"/")
		ok, n, err := s.sameFile(ctx, p, path.Join(cur, sub), ba, bo, progress)
		if err != nil {
			return err
		}
		defer progress()
		if !ok {
			return nil
		}
		tmp := path.Join(path.Dir(p), "."+d.Name()+".link")
		_ = s.root.Remove(tmp)
		if err := linkFile(s.root, path.Join(cur, sub), tmp); err != nil {
			return nil // EPERM, EXDEV...: the copy stays
		}
		if err := s.root.Rename(tmp, p); err != nil {
			_ = s.root.Remove(tmp)
			return fmt.Errorf("storage: %w", err)
		}
		saved += n
		return nil
	})
	if err != nil {
		return saved, err
	}
	// leftovers of an interrupted earlier attempt
	_ = fs.WalkDir(s.root.FS(), rel, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && strings.HasPrefix(d.Name(), ".") && strings.HasSuffix(d.Name(), ".link") {
			_ = s.root.Remove(p)
		}
		return nil
	})
	return saved, nil
}

// sameFile: other is a regular file with exactly a's bytes, compared in
// blocks of len(ba) (bo is as long; LinkUnchanged allocates both once).
func (s *Storage) sameFile(ctx context.Context, a, other string, ba, bo []byte, progress func()) (bool, int64, error) {
	ai, err := s.root.Lstat(a)
	if err != nil {
		return false, 0, fmt.Errorf("storage: %w", err)
	}
	oi, err := s.root.Lstat(other)
	if err != nil || !oi.Mode().IsRegular() || oi.Size() != ai.Size() {
		return false, 0, nil
	}
	fa, err := s.root.Open(a)
	if err != nil {
		return false, 0, fmt.Errorf("storage: %w", err)
	}
	defer func() { _ = fa.Close() }()
	fo, err := s.root.Open(other)
	if err != nil {
		return false, 0, nil
	}
	defer func() { _ = fo.Close() }()
	var read int64
	for {
		if err := ctx.Err(); err != nil {
			return false, 0, err
		}
		na, ea := io.ReadFull(fa, ba)
		no, _ := io.ReadFull(fo, bo)
		if na != no || !bytes.Equal(ba[:na], bo[:no]) {
			return false, 0, nil
		}
		read += int64(na)
		if read%linkProgressBytes < int64(na) {
			progress()
		}
		if ea == io.EOF || ea == io.ErrUnexpectedEOF {
			return true, ai.Size(), nil
		}
		if ea != nil {
			return false, 0, fmt.Errorf("storage: %w", ea)
		}
	}
}

// DeleteStreamDir removes one stream version of an asset (stream,
// stream-<n> or a stream.old-<n> leftover); a missing one is not an error.
func (s *Storage) DeleteStreamDir(assetID, dir string) error {
	if !domain.ValidStreamDir(dir) && !domain.IsStaleStreamDir(dir) {
		return fmt.Errorf("storage: refused stream dir %q", dir)
	}
	enc, err := encodedName(assetID)
	if err != nil {
		return err
	}
	if err := s.root.RemoveAll(path.Join(enc, dir)); err != nil {
		return fmt.Errorf("storage: %w", err)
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

// DeleteRenditions removes from encoded/<assetID> everything but its stream
// directories: rungs, audio, thumbnail. A replaced recording keeps only what
// running sessions play; a missing directory is not an error.
func (s *Storage) DeleteRenditions(assetID string) error {
	name, err := encodedName(assetID)
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(s.root.FS(), name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() && domain.ValidStreamDir(e.Name()) {
			continue
		}
		if err := s.root.RemoveAll(path.Join(name, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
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

// StreamDirs lists encoded/<assetID>'s stream directories, stale ones
// included; a missing asset directory lists none.
func (s *Storage) StreamDirs(assetID string) ([]app.StoredFile, error) {
	name, err := encodedName(assetID)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(s.root.FS(), name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	var out []app.StoredFile
	for _, e := range entries {
		if !e.IsDir() || !domain.ValidStreamDir(e.Name()) && !domain.IsStaleStreamDir(e.Name()) {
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
