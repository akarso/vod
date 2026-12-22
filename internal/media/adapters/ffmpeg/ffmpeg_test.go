package ffmpeg

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/domain"
)

func needFFmpeg(t *testing.T) *Tools {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not in PATH")
	}
	tl, err := New("ffmpeg", "ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

// source writes a synthetic 640x360 clip with a sine tone.
func source(t *testing.T, seconds int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "src.mp4")
	out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi", "-i", "sine",
		"-t", strconv.Itoa(seconds), "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", p).CombinedOutput()
	if err != nil {
		t.Fatalf("make source: %v\n%s", err, out)
	}
	return p
}

func TestTools_ProbeSynthetic(t *testing.T) {
	tl := needFFmpeg(t)
	p, err := tl.Probe(context.Background(), source(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	if p.Width != 640 || p.Height != 360 || !p.HasAudio || p.DurationMS < 2900 || p.DurationMS > 3100 {
		t.Fatalf("Probe = %+v", p)
	}
}

func TestTools_ProbeGarbage(t *testing.T) {
	tl := needFFmpeg(t)
	p := filepath.Join(t.TempDir(), "junk.mov")
	if err := os.WriteFile(p, []byte(strings.Repeat("not a video ", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := tl.Probe(context.Background(), p)
	var rej *domain.Rejection
	if !errors.As(err, &rej) || rej.Code != domain.CodeUnreadable {
		t.Fatalf("Probe(garbage) = %v, want unreadable rejection", err)
	}
}

func TestTools_RunReportsProgressAndEnds(t *testing.T) {
	tl := needFFmpeg(t)
	src := source(t, 3)
	ctx := context.Background()
	p, err := tl.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	args := domain.EncodeArgs(domain.EncodeInput{Src: src, OutDir: out, Preset: "veryfast", AudioLang: "pol", Probe: p, Rungs: domain.Ladder(p.Width, p.Height)})
	var calls int
	var last int64
	tail, err := tl.Run(ctx, args, func(outMS int64, _ float64) { calls++; last = outMS })
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, tail)
	}
	if calls == 0 || last < 2500 {
		t.Fatalf("progress calls %d, last %d ms", calls, last)
	}
	for _, f := range []string{"v360.mp4", "audio.mp4"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Fatal(err)
		}
	}
	info, err := tl.Output(ctx, filepath.Join(out, "v360.mp4"))
	if err != nil || info.Width != 640 || info.Height != 360 || info.DurationMS < 2900 || info.DurationMS > 3100 {
		t.Fatalf("Output = %+v, %v", info, err)
	}
	if _, err := tl.Run(ctx, domain.ThumbArgs(src, filepath.Join(out, "thumb.jpg"), p.DurationMS), nil); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(out, "thumb.jpg")); err != nil || st.Size() == 0 {
		t.Fatalf("thumb: %v", err)
	}
}

// A PAL DV source stores 720x576 with pixels 16:15 wide: it is shown
// 768x576 (4:3), and every output must come out 4:3 with square pixels.
func TestTools_AnamorphicComesOutSquare(t *testing.T) {
	tl := needFFmpeg(t)
	src := filepath.Join(t.TempDir(), "dv.mp4")
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=720x576:rate=25", "-t", "2", "-vf", "setsar=16/15",
		"-c:v", "libx264", "-preset", "ultrafast", src).CombinedOutput(); err != nil {
		t.Fatalf("make source: %v\n%s", err, out)
	}
	ctx := context.Background()
	p, err := tl.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if p.Width != 768 || p.Height != 576 || p.SAR != "16:15" {
		t.Fatalf("Probe = %+v, want 768x576 with SAR 16:15", p)
	}
	out := t.TempDir()
	rungs := domain.Ladder(p.Width, p.Height)
	args := domain.EncodeArgs(domain.EncodeInput{Src: src, OutDir: out, Preset: "veryfast", AudioLang: "pol", Probe: p, Rungs: rungs})
	if tail, err := tl.Run(ctx, args, nil); err != nil {
		t.Fatalf("Run: %v\n%s", err, tail)
	}
	for f, want := range map[string][2]int{"v480.mp4": {640, 480}, "v360.mp4": {480, 360}} {
		info, err := tl.Output(ctx, filepath.Join(out, f))
		if err != nil || info.Width != want[0] || info.Height != want[1] {
			t.Errorf("%s = %+v, %v; want %dx%d", f, info, err, want[0], want[1])
		}
	}
	thumb := filepath.Join(out, "thumb.jpg")
	if tail, err := tl.Run(ctx, domain.ThumbArgs(src, thumb, p.DurationMS), nil); err != nil {
		t.Fatalf("thumb: %v\n%s", err, tail)
	}
	if info, err := tl.Output(ctx, thumb); err != nil || info.Width != 1280 || info.Height != 960 {
		t.Errorf("thumb = %+v, %v; want 1280x960", info, err)
	}
}

func TestTools_RunFailureReturnsStderrTail(t *testing.T) {
	tl := needFFmpeg(t)
	tail, err := tl.Run(context.Background(), []string{"-hide_banner", "-i", "/nonexistent/x.mov", "/tmp/never.mp4"}, nil)
	if err == nil || !strings.Contains(tail, "nonexistent") {
		t.Fatalf("Run = %v, tail %q", err, tail)
	}
}

func TestTools_RunCancelKillsFFmpeg(t *testing.T) {
	tl := needFFmpeg(t)
	src := source(t, 60)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := t.TempDir()
	p, err := tl.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	args := domain.EncodeArgs(domain.EncodeInput{Src: src, OutDir: out, Preset: "slow", AudioLang: "pol", Probe: p, Rungs: domain.Ladder(p.Width, p.Height)})
	start := time.Now()
	_, err = tl.Run(ctx, args, func(int64, float64) { cancel() })
	if err == nil || time.Since(start) > 12*time.Second {
		t.Fatalf("Run after cancel = %v after %s", err, time.Since(start))
	}
}

func TestTools_RunLowersPriority(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("priority is set on Linux only")
	}
	tl := needFFmpeg(t)
	src := source(t, 2)
	nice := make(chan int, 1)
	tl.started = func(pid int) {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			nice <- -100
			return
		}
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+2:]))
		n, _ := strconv.Atoi(f[16]) // field 19 of stat: nice
		nice <- n
	}
	if _, err := tl.Run(context.Background(), []string{"-hide_banner", "-y", "-i", src, "-f", "null", "-"}, nil); err != nil {
		t.Fatal(err)
	}
	if n := <-nice; n != 19 {
		t.Fatalf("ffmpeg nice = %d, want 19", n)
	}
}

func TestNew_MissingBinary(t *testing.T) {
	_, err := New("/nonexistent/ffmpeg", "ffprobe")
	if err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("New = %v", err)
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		_, err := New("ffmpeg", "/nonexistent/ffprobe")
		if err == nil || !strings.Contains(err.Error(), "ffprobe") {
			t.Fatalf("New = %v", err)
		}
	}
}
