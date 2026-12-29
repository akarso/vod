package files

import "os"

// SetLinkFile replaces the hard-link call (a filesystem that refuses links).
func SetLinkFile(f func(r *os.Root, oldname, newname string) error) (restore func()) {
	old := linkFile
	linkFile = f
	return func() { linkFile = old }
}
