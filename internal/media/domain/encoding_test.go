package domain

// testdata/probe/*.json is real ffprobe output
// (ffprobe -v error -print_format json -show_format -show_streams) of 2 s
// synthetic clips, made with FFmpeg 8.0.1 (F="ffmpeg -y"):
//
//	wide:       $F -f lavfi -i testsrc=size=1920x800:rate=24 -f lavfi -i sine -t 2 -c:v libx264 -c:a aac wide.mp4
//	p720:       $F -f lavfi -i testsrc=size=1280x720:rate=25 -f lavfi -i sine -t 2 -c:v libx264 -c:a aac p720.mp4
//	noaudio:    $F -f lavfi -i testsrc=size=640x360:rate=30000/1001 -t 2 -c:v libx264 noaudio.mp4
//	surround:   $F -f lavfi -i testsrc=size=640x360:rate=25 -f lavfi -i "sine,aformat=channel_layouts=5.1" -t 2 -c:v libx264 -c:a aac surround.mp4
//	interlaced: $F -f lavfi -i testsrc=size=720x576:rate=25 -t 2 -vf setfield=tff -flags +ilme+ildct -c:v libx264 -x264opts tff=1 interlaced.mp4
//	portrait:   $F -f lavfi -i testsrc=size=1920x1080:rate=30 -t 2 -c:v libx264 tmp.mp4 && $F -display_rotation 90 -i tmp.mp4 -c copy portrait.mp4
//	audio_only: $F -f lavfi -i sine -t 2 -c:a aac audio_only.m4a
//
// hdr.json is wide.json with color_transfer smpte2084; broken.json is the
// first half of wide.json.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func names(rs []Rung) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Name
	}
	return out
}

func TestLadder(t *testing.T) {
	all := []string{"1080", "720", "480", "360"}
	for _, c := range []struct {
		w, h int
		want []string
	}{
		{1920, 800, all},
		{1280, 720, []string{"720", "480", "360"}},
		{1080, 1920, all},
		{640, 360, []string{"360"}},
		{320, 180, []string{"360"}},
		{3840, 2160, all},
	} {
		if got := names(Ladder(c.w, c.h)); !slices.Equal(got, c.want) {
			t.Errorf("Ladder(%d, %d) = %v, want %v", c.w, c.h, got, c.want)
		}
	}
	r := Ladder(1920, 1080)[0]
	if r.BoxW != 1920 || r.BoxH != 1080 || r.BitrateK != 5000 {
		t.Errorf("1080 rung = %+v", r)
	}
}

func readProbe(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "probe", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseProbe(t *testing.T) {
	for _, c := range []struct {
		name string
		want Probe
	}{
		{"wide", Probe{DurationMS: 2000, VideoMS: 2000, Width: 1920, Height: 800, FrameRate: "24/1", HasAudio: true}},
		{"p720", Probe{DurationMS: 2000, VideoMS: 2000, Width: 1280, Height: 720, FrameRate: "25/1", HasAudio: true}},
		{"noaudio", Probe{DurationMS: 2002, VideoMS: 2002, Width: 640, Height: 360, FrameRate: "30000/1001"}},
		{"surround", Probe{DurationMS: 2000, VideoMS: 2000, Width: 640, Height: 360, FrameRate: "25/1", HasAudio: true}},
		{"interlaced", Probe{DurationMS: 2000, VideoMS: 2000, Width: 720, Height: 576, FrameRate: "25/1", Interlaced: true}},
		{"portrait", Probe{DurationMS: 2000, VideoMS: 2000, Width: 1080, Height: 1920, FrameRate: "30/1"}},
		{"hdr", Probe{DurationMS: 2000, VideoMS: 2000, Width: 1920, Height: 800, FrameRate: "24/1", HasAudio: true, HDR: true}},
		// Non-square pixels: 1440 stored, 1920 shown.
		{"anamorphic", Probe{DurationMS: 2000, VideoMS: 2000, Width: 1920, Height: 1080, SAR: "4:3", FrameRate: "25/1", HasAudio: true}},
		// r_frame_rate that is a time base, not a rate: avg_frame_rate wins.
		{"timebase_rate", Probe{DurationMS: 2002, VideoMS: 2002, Width: 640, Height: 360, FrameRate: "30000/1001"}},
		// No usable rate at all: a PAL default rather than fps=0/0.
		{"no_rate", Probe{DurationMS: 2002, VideoMS: 2002, Width: 640, Height: 360, FrameRate: "25/1"}},
		// Audio runs past the picture: outputs are checked against the picture.
		{"audio_tail", Probe{DurationMS: 2000, VideoMS: 500, Width: 1920, Height: 800, FrameRate: "24/1", HasAudio: true}},
	} {
		got, err := ParseProbe(readProbe(t, c.name))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	for name, code := range map[string]string{"audio_only": CodeNoVideo, "broken": CodeUnreadable} {
		_, err := ParseProbe(readProbe(t, name))
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Code != code {
			t.Errorf("%s: err = %v, want rejection %s", name, err, code)
		}
	}
}

func TestFrameRate(t *testing.T) {
	for _, c := range []struct{ r, avg, want string }{
		{"25/1", "25/1", "25/1"},
		{"60000/1001", "60000/1001", "60000/1001"},
		{"90000/1", "30000/1001", "30000/1001"},
		{"0/0", "24/1", "24/1"},
		{"0/0", "0/0", "25/1"},
		{"", "", "25/1"},
		{"120/1", "120/1", "60/1"},
		{"abc", "1/0", "25/1"},
	} {
		if got := frameRate(c.r, c.avg); got != c.want {
			t.Errorf("frameRate(%q, %q) = %q, want %q", c.r, c.avg, got, c.want)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := Probe{DurationMS: 120_000, Width: 1920, Height: 800, FrameRate: "24/1"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid probe: %v", err)
	}
	for _, c := range []struct {
		p      Probe
		code   string
		detail string
	}{
		{Probe{DurationMS: 500, Width: 1920, Height: 800}, CodeEmpty, ""},
		{Probe{DurationMS: 5000, Width: 320, Height: 120}, CodeTooSmall, "320x120"},
		{Probe{DurationMS: 5000, Width: 300, Height: 200}, CodeTooSmall, "300x200"},
		{Probe{DurationMS: 5000, Width: 1920, Height: 800, HDR: true}, CodeHDR, ""},
	} {
		var rej *Rejection
		if err := c.p.Validate(); !errors.As(err, &rej) || rej.Code != c.code || rej.Detail != c.detail {
			t.Errorf("%+v: err = %v, want %s %q", c.p, err, c.code, c.detail)
		}
	}
}

func contains(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if slices.Equal(args[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func TestEncodeArgs(t *testing.T) {
	p := Probe{DurationMS: 120_000, Width: 1920, Height: 800, FrameRate: "24/1", HasAudio: true}
	in := EncodeInput{Src: "/s/in.mov", OutDir: "/w", Preset: "medium", AudioLang: "pol", Probe: p, Rungs: Ladder(p.Width, p.Height)}
	args := EncodeArgs(in)
	joined := strings.Join(args, " ")
	for _, want := range [][]string{
		{"-i", "/s/in.mov"},
		{"-b:v", "5000k", "-maxrate", "5350k", "-bufsize", "10000k"},
		{"-b:v", "600k", "-maxrate", "642k", "-bufsize", "1200k"},
		{"-force_key_frames", "expr:gte(t,n_forced*2)", "-sc_threshold", "0"},
		{"-preset", "medium", "-profile:v", "high", "-pix_fmt", "yuv420p"},
		{"-map", "0:a:0", "-c:a", "aac", "-b:a", "128k", "-ar", "48000", "-ac", "2", "-metadata:s:a:0", "language=pol", "-vn", "/w/audio.mp4"},
		{"-progress", "pipe:1", "-nostats"},
	} {
		if !contains(args, want...) {
			t.Errorf("args lack %v:\n%s", want, joined)
		}
	}
	for i, n := range []string{"1080", "720", "480", "360"} {
		if !contains(args, "-map", "[v"+string(rune('0'+i))+"]") || !slices.Contains(args, "/w/v"+n+".mp4") {
			t.Errorf("rung %s missing:\n%s", n, joined)
		}
	}
	if !strings.Contains(joined, "fps=24/1") || !strings.Contains(joined, "split=4") || strings.Contains(joined, "bwdif") {
		t.Errorf("filter: %s", joined)
	}
	if !strings.Contains(joined, "scale=w=1920:h=1080:force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1") {
		t.Errorf("scale: %s", joined)
	}

	in.Probe.SAR = "4:3"
	if j := strings.Join(EncodeArgs(in), " "); !strings.Contains(j, "fps=24/1,scale=w=trunc(iw*sar/2)*2:h=ih,setsar=1,split=4") {
		t.Errorf("anamorphic lacks square-pixel scale: %s", j)
	}
	in.Probe.SAR = ""

	in.Probe.Interlaced = true
	if j := strings.Join(EncodeArgs(in), " "); !strings.Contains(j, "bwdif=mode=send_frame") {
		t.Errorf("interlaced lacks bwdif: %s", j)
	}
	in.Probe.HasAudio = false
	if j := strings.Join(EncodeArgs(in), " "); strings.Contains(j, "audio.mp4") || strings.Contains(j, "0:a") {
		t.Errorf("no-audio source maps audio: %s", j)
	}
}

func TestThumbArgs(t *testing.T) {
	args := ThumbArgs("/s/in.mov", "/w/thumb.jpg", 734_200)
	for _, want := range [][]string{
		{"-ss", "73.420", "-i", "/s/in.mov"},
		{"-vf", "thumbnail=n=120,scale=w=trunc(iw*sar/2)*2:h=ih,scale=1280:-2,setsar=1", "-frames:v", "1", "-q:v", "3"},
	} {
		if !contains(args, want...) {
			t.Errorf("args lack %v: %v", want, args)
		}
	}
	if args[len(args)-1] != "/w/thumb.jpg" {
		t.Errorf("last arg = %q", args[len(args)-1])
	}
}

func TestEstimateBytes(t *testing.T) {
	got := EstimateBytes(7_200_000, Ladder(1920, 1080), true)
	want := int64(7200 * 9728 * 125 * 1.1)
	if d := got - want; d < -1 || d > 1 {
		t.Errorf("EstimateBytes = %d, want %d", got, want)
	}
	if EstimateBytes(7_200_000, Ladder(640, 360), false) >= EstimateBytes(7_200_000, Ladder(640, 360), true) {
		t.Error("audio adds nothing")
	}
}

func TestPermanent(t *testing.T) {
	for _, c := range []string{CodeUnreadable, CodeNoVideo, CodeEmpty, CodeTooSmall, CodeHDR} {
		if !Permanent(c) {
			t.Errorf("%s not permanent", c)
		}
	}
	for _, c := range []string{CodeNoSpace, CodeInterrupted, CodeFFmpeg, CodeOutputCheck, CodeCancelled} {
		if Permanent(c) {
			t.Errorf("%s permanent", c)
		}
	}
}

func TestPresetAllowed(t *testing.T) {
	for _, p := range []string{"veryfast", "faster", "fast", "medium", "slow"} {
		if !PresetAllowed(p) {
			t.Errorf("%s refused", p)
		}
	}
	for _, p := range []string{"ultrafast", "veryslow", "", "Medium"} {
		if PresetAllowed(p) {
			t.Errorf("%q allowed", p)
		}
	}
}

func TestAudioLang(t *testing.T) {
	for in, want := range map[string]string{"pl": "pol", "en": "eng", "de": "pol", "": "pol"} {
		if got := AudioLang(in); got != want {
			t.Errorf("AudioLang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJobActive(t *testing.T) {
	for s, want := range map[JobState]bool{JobQueued: true, JobRunning: true, JobSucceeded: false, JobFailed: false, JobCancelled: false} {
		if (Job{State: s}).Active() != want {
			t.Errorf("%s active != %v", s, want)
		}
	}
}
