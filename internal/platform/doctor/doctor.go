// Package doctor runs environment diagnostics for the `doctor` command.
package doctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/akarso/vod/internal/platform/config"
)

type Pinger interface{ Ping(context.Context) error }

// Check is one diagnostic result.
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// Run executes all checks. More checks (e.g. theme compatibility) are appended by callers.
func Run(ctx context.Context, cfg config.Config, db Pinger) []Check {
	var out []Check

	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.Ping(pctx); err != nil {
		out = append(out, Check{Name: "database", Detail: err.Error()})
	} else {
		out = append(out, Check{Name: "database", OK: true, Detail: "reachable"})
	}

	for _, d := range []struct{ name, dir string }{{"theme_dir", cfg.ThemeDir}, {"media_dir", cfg.MediaDir}} {
		if d.dir == "" {
			continue
		}
		st, err := os.Stat(d.dir)
		switch {
		case err != nil:
			out = append(out, Check{Name: d.name, Detail: err.Error()})
		case !st.IsDir():
			out = append(out, Check{Name: d.name, Detail: fmt.Sprintf("%s is not a directory", d.dir)})
		default:
			out = append(out, Check{Name: d.name, OK: true, Detail: d.dir})
		}
	}
	if cfg.MediaDir != "" {
		out = append(out, mediaTitlesWritable(cfg.MediaDir))
	}
	if cfg.StorageDir != "" {
		out = append(out, storageDir(cfg.StorageDir))
	}
	return out
}

var geteuid = os.Geteuid

// mediaTitlesWritable: the admin panel stores uploaded images in <media_dir>/titles.
// It only looks: run as another user it would otherwise create the directory
// with the wrong owner and report OK.
func mediaTitlesWritable(media string) Check {
	return writableDir("media_titles_writable", filepath.Join(media, "titles"), "")
}

// storageDir: serve keeps uploaded recordings there (it creates uploads/ and
// originals/ itself). Like the media check, it never creates anything.
func storageDir(dir string) Check {
	var st syscall.Statfs_t
	free := ""
	if err := syscall.Statfs(dir, &st); err == nil {
		free = fmt.Sprintf(", %.1f GB free", float64(st.Bavail)*float64(st.Bsize)/(1<<30))
	}
	return writableDir("storage_dir", dir, free)
}

// writableDir checks that dir exists and the current user can write in it,
// without creating dir. extra is appended to the detail.
func writableDir(name, dir, extra string) Check {
	st, err := os.Stat(dir)
	switch {
	case os.IsNotExist(err):
		return Check{Name: name, Detail: dir + " is missing; create it owned by the app user (see deploy/README.md)"}
	case err != nil:
		return Check{Name: name, Detail: err.Error()}
	case !st.IsDir():
		return Check{Name: name, Detail: dir + " is not a directory"}
	}
	owner := "owner uid ?"
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		owner = fmt.Sprintf("owner uid %d", sys.Uid)
	}
	if geteuid() == 0 {
		return Check{Name: name, Detail: fmt.Sprintf("%s (%s%s): running as root proves nothing about the app user; run sudo -u vod vod doctor", dir, owner, extra)}
	}
	f, err := os.CreateTemp(dir, ".doctor-*")
	if err != nil {
		return Check{Name: name, Detail: fmt.Sprintf("%s (%s%s): %v", dir, owner, extra, err)}
	}
	_ = f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return Check{Name: name, Detail: err.Error()}
	}
	return Check{Name: name, OK: true, Detail: fmt.Sprintf("%s (%s%s)", dir, owner, extra)}
}

// AllOK reports whether every check passed.
func AllOK(cs []Check) bool {
	for _, c := range cs {
		if !c.OK {
			return false
		}
	}
	return true
}
