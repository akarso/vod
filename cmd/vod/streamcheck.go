package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/doctor"
	"github.com/akarso/vod/internal/playback/adapters/securelink"
	playbackapp "github.com/akarso/vod/internal/playback/app"
)

// streamChecks: with storage_dir set, can nginx serve the recordings? The
// secret is set, the ready recordings' files are readable by the group, and
// nginx answers the check file with the app's secret.
func streamChecks(ctx context.Context, cfg config.Config, ready func(context.Context) ([]playbackapp.ReadyAsset, error), client *http.Client) []doctor.Check {
	if cfg.StorageDir == "" {
		return nil
	}
	out := []doctor.Check{secretCheck(cfg), filesCheck(ctx, cfg.StorageDir, ready), privateCheck(cfg.StorageDir)}
	if cfg.StreamSecret != "" {
		out = append(out, nginxCheck(ctx, cfg, client))
	}
	return out
}

// privateCheck: nginx's group reaches encoded/ only; originals, uploads and
// work in progress have no group or other bits.
func privateCheck(storage string) doctor.Check {
	var open []string
	for _, d := range mediafiles.PrivateDirs {
		if info, err := os.Stat(filepath.Join(storage, d)); err == nil && info.Mode().Perm()&0o077 != 0 {
			open = append(open, fmt.Sprintf("%s (%v)", d, info.Mode().Perm()))
		}
	}
	if len(open) > 0 {
		return doctor.Check{Name: "storage_private", Detail: "readable beyond the owner: " + strings.Join(open, ", ") + "; run vod media:fix-permissions"}
	}
	return doctor.Check{Name: "storage_private", OK: true, Detail: "originals, uploads and work are the owner's only"}
}

func secretCheck(cfg config.Config) doctor.Check {
	if cfg.StreamSecret == "" {
		return doctor.Check{Name: "stream_secret", Detail: "set VOD_STREAM_SECRET (see deploy/README.md)"}
	}
	return doctor.Check{Name: "stream_secret", OK: true, Detail: "set"}
}

func filesCheck(ctx context.Context, storage string, ready func(context.Context) ([]playbackapp.ReadyAsset, error)) doctor.Check {
	assets, err := ready(ctx)
	if err != nil {
		return doctor.Check{Name: "stream_files", Detail: "cannot list ready recordings: " + err.Error()}
	}
	var bad, problems []string
	for _, a := range assets {
		if a.Dir == "" {
			problems = append(problems, fmt.Sprintf("recording %[1]s has no current stream directory; if encoded/%[1]s/stream is complete: "+
				"INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ('%[1]s', 'stream', 'current')", a.ID))
			continue
		}
		if _, err := os.Stat(filepath.Join(storage, "encoded", a.ID, a.Dir)); errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Sprintf("recording %s: current stream directory encoded/%s/%s is missing", a.ID, a.ID, a.Dir))
			continue
		}
		if !pathReadable(storage, a.ID, a.Dir, "master.m3u8") || !treeReadable(filepath.Join(storage, "encoded", a.ID, a.Dir)) {
			bad = append(bad, a.ID)
		}
	}
	if len(bad) > 0 {
		shown := bad[:min(3, len(bad))]
		problems = append(problems, fmt.Sprintf("%d recordings not readable by nginx's group (%s); run vod media:fix-permissions", len(bad), strings.Join(shown, ", ")))
	}
	if len(problems) == 0 {
		return doctor.Check{Name: "stream_files", OK: true, Detail: fmt.Sprintf("%d ready recordings readable by the group", len(assets))}
	}
	return doctor.Check{Name: "stream_files", Detail: strings.Join(problems, "; ")}
}

// pathReadable: nginx, as the group, can pass through encoded/ and each
// directory below it to the file named by the last part.
func pathReadable(storage string, parts ...string) bool {
	p := filepath.Join(storage, "encoded")
	if !groupReadable(p, 0o050) {
		return false
	}
	for i, part := range parts {
		p = filepath.Join(p, part)
		want := os.FileMode(0o050)
		if i == len(parts)-1 {
			want = 0o040
		}
		if !groupReadable(p, want) {
			return false
		}
	}
	return true
}

// treeReadable: every directory and file under dir is readable by the group
// (a fixed playlist with 0600 segments still fails on the segments).
func treeReadable(dir string) bool {
	ok := true
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			ok = false
		case d.IsDir():
			ok = groupReadable(p, 0o050)
		case d.Type().IsRegular():
			ok = groupReadable(p, 0o040)
		}
		if !ok {
			return fs.SkipAll
		}
		return nil
	})
	return ok
}

// groupReadable: p has the mode bits want for the group, and the process's group.
func groupReadable(p string, want os.FileMode) bool {
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm()&want != want {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Gid) == os.Getgid()
}

func nginxCheck(ctx context.Context, cfg config.Config, client *http.Client) doctor.Check {
	signer, err := securelink.New(cfg.StreamSecret, cfg.StreamTTL)
	if err != nil {
		return doctor.Check{Name: "stream_nginx", Detail: err.Error()}
	}
	base := cfg.NginxURL
	if base == "" {
		base = cfg.BaseURL
	}
	base = strings.TrimSuffix(base, "/")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+signer.CheckPath(time.Now()), nil)
	if err != nil {
		return doctor.Check{Name: "stream_nginx", Detail: err.Error()}
	}
	resp, err := client.Do(req)
	if err != nil {
		return doctor.Check{Name: "stream_nginx", Detail: fmt.Sprintf("cannot reach nginx at %s: %v", base, err)}
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return doctor.Check{Name: "stream_nginx", OK: true, Detail: base + " serves signed stream links"}
	case http.StatusForbidden:
		// nginx answers 403 for a bad signature and for a file it may not read
		if !pathReadable(cfg.StorageDir, mediafiles.CheckDir, "stream", "check.m3u8") {
			return doctor.Check{Name: "stream_nginx", Detail: "nginx cannot read the recording files (permissions); run vod media:fix-permissions"}
		}
		return doctor.Check{Name: "stream_nginx", Detail: "nginx and the app hold different stream secrets"}
	case http.StatusNotFound:
		return doctor.Check{Name: "stream_nginx", Detail: "nginx cannot see the recording files (mount, permissions)"}
	default:
		return doctor.Check{Name: "stream_nginx", Detail: fmt.Sprintf("nginx answered the check file with %d", resp.StatusCode)}
	}
}
