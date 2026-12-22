// Package ffmpeg runs ffprobe and ffmpeg for the encoder. ffmpeg runs at
// the lowest CPU and I/O priority, so encoding yields to serve.
package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

// stopGrace is how long ffmpeg gets to exit after SIGTERM before SIGKILL.
const stopGrace = 10 * time.Second

// tailBytes is how much of ffmpeg's stderr is kept for the error detail.
const tailBytes = 4 << 10

// Tools implements app.Tools.
type Tools struct {
	ffmpeg, ffprobe, packager string
	started                   func(pid int) // test hook
}

var _ app.Tools = (*Tools)(nil)

// New finds the three programs, checks that ffmpeg has libx264 and that
// the packager runs.
func New(ffmpegPath, ffprobePath, packagerPath string) (*Tools, error) {
	ff, err := exec.LookPath(ffmpegPath)
	if err != nil {
		return nil, fmt.Errorf("ffmpeg not found (%s): %w", ffmpegPath, err)
	}
	fp, err := exec.LookPath(ffprobePath)
	if err != nil {
		return nil, fmt.Errorf("ffprobe not found (%s): %w", ffprobePath, err)
	}
	out, err := exec.Command(ff, "-hide_banner", "-encoders").Output()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg -encoders: %w", err)
	}
	if !bytes.Contains(out, []byte("libx264")) {
		return nil, errors.New("ffmpeg has no libx264 encoder")
	}
	pk, err := exec.LookPath(packagerPath)
	if err != nil {
		return nil, fmt.Errorf("packager not found (%s): %w", packagerPath, err)
	}
	if err := exec.Command(pk, "--version").Run(); err != nil {
		return nil, fmt.Errorf("packager --version (%s): %w", pk, err)
	}
	return &Tools{ffmpeg: ff, ffprobe: fp, packager: pk}, nil
}

// Version is the first line of ffmpeg -version.
func (t *Tools) Version(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, t.ffmpeg, "-version").Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return line
}

func probeArgs(path string) []string {
	return []string{"-protocol_whitelist", "file", "-v", "error", "-print_format", "json", "-show_format", "-show_streams", path}
}

func (t *Tools) probe(ctx context.Context, path string) (domain.Probe, error) {
	var stderr tail
	cmd := exec.CommandContext(ctx, t.ffprobe, probeArgs(path)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return domain.Probe{}, ctx.Err()
	}
	if err != nil {
		return domain.Probe{}, &domain.Rejection{Code: domain.CodeUnreadable, Detail: strings.TrimSpace(stderr.String())}
	}
	return domain.ParseProbe(out)
}

func (t *Tools) Probe(ctx context.Context, path string) (domain.Probe, error) {
	return t.probe(ctx, path)
}

func (t *Tools) Output(ctx context.Context, path string) (app.OutputInfo, error) {
	p, err := t.probe(ctx, path)
	if err != nil {
		return app.OutputInfo{}, err
	}
	return app.OutputInfo{Width: p.Width, Height: p.Height, DurationMS: p.DurationMS}, nil
}

func (t *Tools) Run(ctx context.Context, args []string, progress func(outMS int64, speed float64)) (string, error) {
	return t.run(ctx, t.ffmpeg, "ffmpeg", args, progress)
}

// Package runs Shaka Packager the way Run runs ffmpeg.
func (t *Tools) Package(ctx context.Context, args []string) (string, error) {
	return t.run(ctx, t.packager, "packager", args, nil)
}

// run starts bin at low priority, stops it with SIGTERM when ctx ends and
// keeps the tail of its stderr. progress reads ffmpeg's -progress output.
func (t *Tools) run(ctx context.Context, bin, name string, args []string, progress func(outMS int64, speed float64)) (string, error) {
	var stderr tail
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	exited := make(chan struct{})
	if err := startLowPriority(cmd, exited); err != nil {
		return "", err
	}
	defer close(exited) // after Wait; also on a panic, or the thread stays
	if t.started != nil {
		t.started(cmd.Process.Pid)
	}
	readProgress(stdout, progress)
	err = cmd.Wait()
	if ctx.Err() != nil {
		return stderr.String(), ctx.Err()
	}
	if err != nil {
		return stderr.String(), fmt.Errorf("%s: %w", name, err)
	}
	return stderr.String(), nil
}

// Duration is the length of any media file (also audio only), in ms.
func (t *Tools) Duration(ctx context.Context, path string) (int64, error) {
	out, err := exec.CommandContext(ctx, t.ffprobe, "-protocol_whitelist", "file", "-v", "error",
		"-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	sec, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0, fmt.Errorf("ffprobe %s: duration %q", path, out)
	}
	return int64(sec*1000 + 0.5), nil
}

// PackagerVersion is Shaka Packager's version line.
func (t *Tools) PackagerVersion(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, t.packager, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// startLowPriority starts cmd from an OS thread whose CPU and I/O priority
// were lowered first, so ffmpeg and every thread it starts inherit them.
// ffmpeg gets SIGKILL when that thread ends (the parent-death signal is
// tied to the thread, not the process), so the thread stays until exited
// is closed after cmd.Wait; it is never unlocked: Go ends it with the
// goroutine.
func startLowPriority(cmd *exec.Cmd, exited <-chan struct{}) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		lowerPriority()
		dieWithParent(cmd)
		err := cmd.Start()
		done <- err
		if err == nil {
			<-exited
		}
	}()
	return <-done
}

// readProgress reads ffmpeg's -progress key=value blocks until EOF.
func readProgress(r io.Reader, progress func(outMS int64, speed float64)) {
	sc := bufio.NewScanner(r)
	var outMS int64
	var speed float64
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "out_time_us":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
				outMS = n / 1000
			}
		case "speed":
			if f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "x"), 64); err == nil {
				speed = f
			}
		case "progress":
			if progress != nil {
				progress(outMS, speed)
			}
		}
	}
	_, _ = io.Copy(io.Discard, r)
}

// tail keeps the last tailBytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailBytes {
		t.buf = t.buf[len(t.buf)-tailBytes:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
