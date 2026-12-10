package theme

import (
	"errors"
	"io/fs"
	"slices"
)

type overlay struct{ top, base fs.FS }

// Overlay reads from top and falls back to base for files top does not have.
// Directory listings are merged (top wins on name clashes). Invalid paths
// (".." segments, absolute paths) are rejected.
func Overlay(top, base fs.FS) fs.FS { return overlay{top, base} }

func (o overlay) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := o.top.Open(name)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return o.base.Open(name)
}

func (o overlay) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	top, topErr := fs.ReadDir(o.top, name)
	base, baseErr := fs.ReadDir(o.base, name)
	if topErr != nil && baseErr != nil {
		if errors.Is(topErr, fs.ErrNotExist) {
			return nil, baseErr
		}
		return nil, topErr
	}
	seen := map[string]bool{}
	var out []fs.DirEntry
	for _, es := range [][]fs.DirEntry{top, base} {
		for _, e := range es {
			if !seen[e.Name()] {
				seen[e.Name()] = true
				out = append(out, e)
			}
		}
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int {
		switch {
		case a.Name() < b.Name():
			return -1
		case a.Name() > b.Name():
			return 1
		}
		return 0
	})
	return out, nil
}
