package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/domain"
)

func needFFmpeg(t *testing.T) *Tools {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not in PATH")
	}
	ff, _ := exec.LookPath("ffmpeg")
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not in PATH")
	}
	return &Tools{ffmpeg: ff, ffprobe: fp} // without the packager check of New
}

// needPackager is needFFmpeg with Shaka Packager, through New.
func needPackager(t *testing.T) *Tools {
	t.Helper()
	needFFmpeg(t)
	if _, err := exec.LookPath("packager"); err != nil {
		t.Skip("packager not in PATH")
	}
	tl, err := New("ffmpeg", "ffprobe", "packager")
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

// encodeFor encodes src's ladder into a new directory, as the encoder does.
func encodeFor(t *testing.T, tl *Tools, src string) (domain.Probe, []domain.Rendition, string) {
	t.Helper()
	ctx := context.Background()
	p, err := tl.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rungs := domain.Ladder(p.Width, p.Height)
	if tail, err := tl.Run(ctx, domain.EncodeArgs(domain.EncodeInput{Src: src, OutDir: dir, Preset: "veryfast", AudioLang: "pol", Probe: p, Rungs: rungs}), nil); err != nil {
		t.Fatalf("Run: %v\n%s", err, tail)
	}
	rends := make([]domain.Rendition, len(rungs))
	for i, r := range rungs {
		rends[i] = domain.Rendition{Name: r.Name, BitrateK: r.BitrateK}
	}
	return p, rends, dir
}

func TestTools_PackageProducesStream(t *testing.T) {
	tl := needPackager(t)
	p, rends, dir := encodeFor(t, tl, source(t, 7))
	out := filepath.Join(t.TempDir(), "stream")
	tail, err := tl.Package(context.Background(), domain.PackageArgs(domain.PackageInput{InDir: dir, OutDir: out, Lang: "pol", Rungs: rends, HasAudio: p.HasAudio}))
	if err != nil {
		t.Fatalf("Package: %v\n%s", err, tail)
	}
	for _, f := range []string{"master.m3u8", "manifest.mpd", "v360/init.mp4", "v360/1.m4s", "v360/index.m3u8", "audio/index.m3u8", "audio/init.mp4"} {
		if st, err := os.Stat(filepath.Join(out, f)); err != nil || st.Size() == 0 {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestTools_PackageNoAudio(t *testing.T) {
	tl := needPackager(t)
	src := makeClip(t, "mute.mp4", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-t", "7", "-c:v", "libx264", "-preset", "ultrafast")
	p, rends, dir := encodeFor(t, tl, src)
	out := filepath.Join(t.TempDir(), "stream")
	if tail, err := tl.Package(context.Background(), domain.PackageArgs(domain.PackageInput{InDir: dir, OutDir: out, Lang: "pol", Rungs: rends, HasAudio: p.HasAudio})); err != nil {
		t.Fatalf("Package: %v\n%s", err, tail)
	}
	if _, err := os.Stat(filepath.Join(out, "audio")); !os.IsNotExist(err) {
		t.Fatalf("audio/ for a mute source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "master.m3u8")); err != nil {
		t.Fatal(err)
	}
}

func TestTools_PackageFailureReturnsTail(t *testing.T) {
	tl := needPackager(t)
	out := t.TempDir()
	tail, err := tl.Package(context.Background(), domain.PackageArgs(domain.PackageInput{InDir: "/nonexistent", OutDir: out, Lang: "pol",
		Rungs: []domain.Rendition{{Name: "360"}}}))
	if err == nil || strings.TrimSpace(tail) == "" {
		t.Fatalf("Package = %v, tail %q; want an error with stderr", err, tail)
	}
}

func TestTools_DurationOfAudio(t *testing.T) {
	tl := needFFmpeg(t)
	_, _, dir := encodeFor(t, tl, source(t, 7))
	ms, err := tl.Duration(context.Background(), filepath.Join(dir, "audio.mp4"))
	if err != nil || ms < 6800 || ms > 7200 {
		t.Fatalf("Duration = %d, %v; want ~7000", ms, err)
	}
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
	if _, err := tl.Run(ctx, domain.ThumbArgs(src, filepath.Join(out, "thumb.jpg"), p), nil); err != nil {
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
	if tail, err := tl.Run(ctx, domain.ThumbArgs(src, thumb, p), nil); err != nil {
		t.Fatalf("thumb: %v\n%s", err, tail)
	}
	if w, h := jpegSize(t, thumb); w != 768 || h != 576 { // shown size, not upscaled
		t.Errorf("thumb = %dx%d, want 768x576", w, h)
	}
}

// make runs ffmpeg with args, writing dst in a temp dir.
func makeClip(t *testing.T, name string, args ...string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), name)
	full := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, append(args, dst)...)
	if out, err := exec.Command("ffmpeg", full...).CombinedOutput(); err != nil {
		t.Fatalf("make %s: %v\n%s", name, err, out)
	}
	return dst
}

// encode probes src and runs the ladder and the thumbnail into a new dir.
func encode(t *testing.T, tl *Tools, src string) (domain.Probe, string) {
	t.Helper()
	ctx := context.Background()
	p, err := tl.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	args := domain.EncodeArgs(domain.EncodeInput{Src: src, OutDir: out, Preset: "veryfast", AudioLang: "pol", Probe: p, Rungs: domain.Ladder(p.Width, p.Height)})
	if tail, err := tl.Run(ctx, args, nil); err != nil {
		t.Fatalf("Run: %v\n%s", err, tail)
	}
	if tail, err := tl.Run(ctx, domain.ThumbArgs(src, filepath.Join(out, "thumb.jpg"), p), nil); err != nil {
		t.Fatalf("thumb: %v\n%s", err, tail)
	}
	return p, out
}

func TestTools_SmallSourceNotUpscaled(t *testing.T) {
	tl := needFFmpeg(t)
	src := smallClip(t)
	_, out := encode(t, tl, src)
	info, err := tl.Output(context.Background(), filepath.Join(out, "v360.mp4"))
	if err != nil || info.Width != 320 || info.Height != 180 {
		t.Errorf("v360 = %+v, %v; want 320x180 (the source)", info, err)
	}
	if w, h := jpegSize(t, filepath.Join(out, "thumb.jpg")); w != 320 || h != 180 {
		t.Errorf("thumb = %dx%d, want 320x180", w, h)
	}
}

func jpegSize(t *testing.T, path string) (int, int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	c, err := jpeg.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return c.Width, c.Height
}

// ffprobe reads local files only: no network, no data: or concat: inputs.
func TestProbeArgs_LocalFilesOnly(t *testing.T) {
	if !slices.Contains(probeArgs("/s/in.mov"), "-protocol_whitelist") || !strings.Contains(strings.Join(probeArgs("/s/in.mov"), " "), "-protocol_whitelist file ") {
		t.Fatalf("probeArgs = %v", probeArgs("/s/in.mov"))
	}
}

func smallClip(t *testing.T) string {
	return makeClip(t, "small.mp4", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=25", "-t", "2", "-c:v", "libx264", "-preset", "ultrafast")
}

// Matroska: 2 s of picture, 5 s of sound. The rungs last 2 s.
func TestTools_MKVAudioLongerThanPicture(t *testing.T) {
	tl := needFFmpeg(t)
	src := makeClip(t, "tail.mkv", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25:duration=2",
		"-f", "lavfi", "-i", "sine=duration=5", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "libopus")
	p, out := encode(t, tl, src)
	if p.VideoMS < 1900 || p.VideoMS > 2100 || p.DurationMS < 4900 {
		t.Fatalf("Probe = %+v, want VideoMS ~2000, DurationMS ~5000", p)
	}
	info, err := tl.Output(context.Background(), filepath.Join(out, "v360.mp4"))
	if err != nil || info.DurationMS < p.VideoMS-1000 || info.DurationMS > p.VideoMS+1000 {
		t.Fatalf("v360 = %+v, %v; want ~%d ms", info, err, p.VideoMS)
	}
}

// Deinterlacing before fps= keeps 25 frames a second (no doubled frames).
func TestTools_InterlacedEncodes(t *testing.T) {
	tl := needFFmpeg(t)
	src := makeClip(t, "dv.mp4", "-f", "lavfi", "-i", "testsrc=size=720x576:rate=25", "-t", "2",
		"-vf", "setfield=tff", "-flags", "+ilme+ildct", "-c:v", "libx264", "-x264opts", "tff=1", "-preset", "ultrafast")
	p, out := encode(t, tl, src)
	if !p.Interlaced || p.FrameRate != "25/1" {
		t.Fatalf("Probe = %+v, want interlaced 25/1", p)
	}
	n, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0",
		"-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", filepath.Join(out, "v480.mp4")).Output()
	if err != nil || strings.TrimSpace(string(n)) != "50" {
		t.Fatalf("v480 frames = %q, %v; want 50", n, err)
	}
}

// A playlist pointing at local files is refused, whatever it is named.
func TestTools_PlaylistRefused(t *testing.T) {
	tl := needFFmpeg(t)
	seg := makeClip(t, "seg.ts", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-t", "2", "-c:v", "libx264", "-preset", "ultrafast")
	list := filepath.Join(filepath.Dir(seg), "list.m3u8")
	body := "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\nseg.ts\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(list, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := tl.Probe(context.Background(), list)
	var rej *domain.Rejection
	if !errors.As(err, &rej) || rej.Code != domain.CodeUnreadable {
		t.Fatalf("Probe(playlist) = %v, want unreadable", err)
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

// An encoder killed outright (OOM, SIGKILL, a manual run's terminal
// closed) takes its ffmpeg with it, so the disk work stops too.
func TestTools_FFmpegDiesWithEncoder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("parent-death signal is Linux only")
	}
	needFFmpeg(t)
	helper := exec.Command(os.Args[0], "-test.run=^TestFFmpegHelper$")
	helper.Env = append(os.Environ(), "VOD_FFMPEG_HELPER=1")
	out, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "ffmpeg pid "); ok {
			pid, _ = strconv.Atoi(v)
			break
		}
	}
	if pid == 0 {
		_ = helper.Process.Kill()
		t.Fatal("helper did not start ffmpeg")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	_ = helper.Process.Kill()
	_ = helper.Wait()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !alive(pid) {
			return
		}
	}
	t.Fatalf("ffmpeg %d still running after its encoder was killed", pid)
}

// A panic between start and wait must not keep the priority thread, and
// with it ffmpeg, alive.
func TestTools_PanicAfterStartEndsFFmpeg(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("parent-death signal is Linux only")
	}
	tl := needFFmpeg(t)
	var pid int
	tl.started = func(p int) { pid = p; panic("boom") }
	func() {
		defer func() { _ = recover() }()
		_, _ = tl.Run(context.Background(), []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=rate=25", "-f", "null", "-"}, nil)
	}()
	if pid == 0 {
		t.Fatal("ffmpeg not started")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !alive(pid) {
			return
		}
	}
	t.Fatalf("ffmpeg %d still running after the panic", pid)
}

// alive: the process exists and is not a zombie.
func alive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	return string(b[strings.LastIndexByte(string(b), ')')+2]) != "Z"
}

// TestFFmpegHelper is the encoder TestTools_FFmpegDiesWithEncoder kills.
func TestFFmpegHelper(t *testing.T) {
	if os.Getenv("VOD_FFMPEG_HELPER") != "1" {
		t.Skip("helper process only")
	}
	tl := needFFmpeg(t)
	tl.started = func(pid int) { fmt.Printf("ffmpeg pid %d\n", pid) }
	_, _ = tl.Run(context.Background(), []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=rate=25", "-f", "null", "-"}, nil)
}

func TestNew_MissingPackager(t *testing.T) {
	needFFmpeg(t)
	_, err := New("ffmpeg", "ffprobe", "/nonexistent/packager")
	if err == nil || !strings.Contains(err.Error(), "packager") {
		t.Fatalf("New = %v", err)
	}
}

func TestNew_MissingBinary(t *testing.T) {
	_, err := New("/nonexistent/ffmpeg", "ffprobe", "packager")
	if err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("New = %v", err)
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		_, err := New("ffmpeg", "/nonexistent/ffprobe", "packager")
		if err == nil || !strings.Contains(err.Error(), "ffprobe") {
			t.Fatalf("New = %v", err)
		}
	}
}
