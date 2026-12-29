package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/doctor"
	"github.com/akarso/vod/internal/playback/adapters/securelink"
)

// streamChecks: with storage_dir set, can nginx serve the recordings? The
// secret is set, the ready recordings' files are readable by the group, and
// nginx answers the check file with the app's secret.
func streamChecks(ctx context.Context, cfg config.Config, ready func(context.Context) ([]string, error), client *http.Client) []doctor.Check {
	if cfg.StorageDir == "" {
		return nil
	}
	out := []doctor.Check{secretCheck(cfg), filesCheck(ctx, cfg.StorageDir, ready)}
	if cfg.StreamSecret != "" {
		out = append(out, nginxCheck(ctx, cfg, client))
	}
	return out
}

func secretCheck(cfg config.Config) doctor.Check {
	if cfg.StreamSecret == "" {
		return doctor.Check{Name: "stream_secret", Detail: "set VOD_STREAM_SECRET (see deploy/README.md)"}
	}
	return doctor.Check{Name: "stream_secret", OK: true, Detail: "set"}
}

func filesCheck(ctx context.Context, storage string, ready func(context.Context) ([]string, error)) doctor.Check {
	ids, err := ready(ctx)
	if err != nil {
		return doctor.Check{Name: "stream_files", Detail: "cannot list ready recordings: " + err.Error()}
	}
	var bad []string
	for _, id := range ids {
		dir := filepath.Join(storage, "encoded", id, "stream")
		if !groupReadable(dir, 0o050) || !groupReadable(filepath.Join(dir, "master.m3u8"), 0o040) {
			bad = append(bad, id)
		}
	}
	if len(bad) == 0 {
		return doctor.Check{Name: "stream_files", OK: true, Detail: fmt.Sprintf("%d ready recordings readable by the group", len(ids))}
	}
	shown := bad[:min(3, len(bad))]
	return doctor.Check{Name: "stream_files", Detail: fmt.Sprintf("%d recordings not readable by nginx's group (%s); run vod media:fix-permissions", len(bad), strings.Join(shown, ", "))}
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
		return doctor.Check{Name: "stream_nginx", Detail: "nginx and the app hold different stream secrets"}
	case http.StatusNotFound:
		return doctor.Check{Name: "stream_nginx", Detail: "nginx cannot see the recording files (mount, permissions)"}
	default:
		return doctor.Check{Name: "stream_nginx", Detail: fmt.Sprintf("nginx answered the check file with %d", resp.StatusCode)}
	}
}
