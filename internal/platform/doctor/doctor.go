// Package doctor runs environment diagnostics for the `doctor` command.
package doctor

import (
	"context"
	"fmt"
	"os"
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
	return out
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
