package main

import (
	"errors"
	"fmt"
	"os"

	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
)

var geteuid = os.Geteuid

// runMediaFixPermissions gives files encoded before streams were served the
// modes and group nginx needs to read them.
func runMediaFixPermissions(e env) error {
	if e.cfg.StorageDir == "" {
		return errors.New("media:fix-permissions needs storage_dir (VOD_STORAGE_DIR)")
	}
	if geteuid() == 0 {
		return errors.New("media:fix-permissions: run as the owner of storage_dir, not as root")
	}
	n, err := mediafiles.FixPermissions(e.cfg.StorageDir, os.Getgid())
	if _, werr := fmt.Fprintf(e.stdout, "fixed %d entries\n", n); werr != nil && err == nil {
		err = werr
	}
	return err // lists every entry it could not fix; the exit code is then non-zero
}
