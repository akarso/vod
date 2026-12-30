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
//	anamorphic: $F -f lavfi -i testsrc=size=1440x1080:rate=25 -f lavfi -i sine -t 2 -vf setsar=4/3 -c:v libx264 -c:a aac anamorphic.mp4
//	mkv_audio_tail: $F -f lavfi -i testsrc=size=640x360:rate=25:duration=2 -f lavfi -i sine=duration=5 -c:v libx264 -c:a libopus tail.mkv
//	cover_art:  $F -f lavfi -i sine=duration=3 -f lavfi -i testsrc=size=500x500:rate=1 -frames:v 1 -map 0 -map 1 -c:a aac -c:v mjpeg -disposition:v:0 attached_pic cover.m4a
//
// hdr.json is wide.json with color_transfer smpte2084; broken.json is the
// first half of wide.json. timebase_rate and no_rate are noaudio.json with
// other frame rates; audio_tail is wide.json with a 0.5 s video stream.

import (
	"encoding/json"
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
	// Matroska keeps a stream's length in tags.DURATION only.
	if got, err := ParseProbe(readProbe(t, "mkv_audio_tail")); err != nil || got.VideoMS != 2000 || got.DurationMS != 5008 {
		t.Errorf("mkv_audio_tail: got %+v, %v; want VideoMS 2000, DurationMS 5008", got, err)
	}
	for name, code := range map[string]string{"audio_only": CodeNoVideo, "cover_art": CodeNoVideo, "broken": CodeUnreadable} {
		_, err := ParseProbe(readProbe(t, name))
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Code != code {
			t.Errorf("%s: err = %v, want rejection %s", name, err, code)
		}
	}
}

// edit changes a fixture's JSON before parsing it.
func edit(t *testing.T, name string, change func(format, video map[string]any)) []byte {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(readProbe(t, name), &d); err != nil {
		t.Fatal(err)
	}
	var video map[string]any
	for _, s := range d["streams"].([]any) {
		if m := s.(map[string]any); m["codec_type"] == "video" {
			video = m
			break
		}
	}
	change(d["format"].(map[string]any), video)
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Only containers on the upload list are opened: a playlist or an image
// sequence that ffprobe would follow is refused.
func TestParseProbe_UnknownFormatRefused(t *testing.T) {
	for _, f := range []string{"hls", "concat", "image2", "lavfi", "", "m4a", "mp4x", "hls,mp4x"} {
		_, err := ParseProbe(edit(t, "wide", func(format, _ map[string]any) { format["format_name"] = f }))
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Code != CodeUnreadable {
			t.Errorf("format %q: err = %v, want unreadable", f, err)
		}
	}
	// any known demuxer name in the list: a later FFmpeg may add aliases
	for _, f := range []string{"mov,mp4,m4a,3gp,3g2,mj2", "matroska,webm", "mxf", "avi", "mov,mp4,m4a,3gp,3g2,mj2,heif", "matroska"} {
		if _, err := ParseProbe(edit(t, "wide", func(format, _ map[string]any) { format["format_name"] = f })); err != nil {
			t.Errorf("format %q refused: %v", f, err)
		}
	}
}

// Interlaced files often give the field rate as r_frame_rate; the frame
// rate is avg_frame_rate then, or fps= doubles every frame.
func TestParseProbe_InterlacedFieldRate(t *testing.T) {
	got, err := ParseProbe(edit(t, "interlaced", func(_, v map[string]any) {
		v["r_frame_rate"], v["avg_frame_rate"] = "50/1", "25/1"
	}))
	if err != nil || got.FrameRate != "25/1" {
		t.Fatalf("got %+v, %v; want FrameRate 25/1", got, err)
	}
	// a progressive 50 fps source keeps its rate
	got, err = ParseProbe(edit(t, "p720", func(_, v map[string]any) {
		v["r_frame_rate"], v["avg_frame_rate"] = "50/1", "50/1"
	}))
	if err != nil || got.FrameRate != "50/1" {
		t.Fatalf("got %+v, %v; want FrameRate 50/1", got, err)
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
		{"-protocol_whitelist", "file", "-i", "/s/in.mov"},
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
	// never larger than the source: min() keeps a small source's size
	if !strings.Contains(joined, `scale=w=min(1920\,iw):h=min(1080\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1`) {
		t.Errorf("scale: %s", joined)
	}

	in.Probe.SAR = "4:3"
	if j := strings.Join(EncodeArgs(in), " "); !strings.Contains(j, "[0:v]scale=w=trunc(iw*sar/2)*2:h=ih,fps=24/1,setsar=1,split=4") {
		t.Errorf("anamorphic lacks square-pixel scale: %s", j)
	}
	in.Probe.SAR = ""

	// deinterlace first: fps= on still-interlaced frames mixes fields
	in.Probe.Interlaced = true
	if j := strings.Join(EncodeArgs(in), " "); !strings.Contains(j, "[0:v]bwdif=mode=send_frame,fps=24/1,setsar=1") {
		t.Errorf("interlaced lacks bwdif: %s", j)
	}
	in.Probe.HasAudio = false
	if j := strings.Join(EncodeArgs(in), " "); strings.Contains(j, "audio.mp4") || strings.Contains(j, "0:a") {
		t.Errorf("no-audio source maps audio: %s", j)
	}
}

func TestThumbArgs(t *testing.T) {
	p := Probe{DurationMS: 734_200, VideoMS: 734_200, Width: 1920, Height: 800, FrameRate: "24/1"}
	args := ThumbArgs("/s/in.mov", "/w/thumb.jpg", p)
	fit := `scale=w=trunc(iw*sar/2)*2:h=ih,scale=w=min(1280\,iw):h=min(720\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1`
	for _, want := range [][]string{
		{"-ss", "73.420", "-protocol_whitelist", "file", "-i", "/s/in.mov"},
		{"-vf", "thumbnail=n=120," + fit, "-frames:v", "1", "-q:v", "3"},
	} {
		if !contains(args, want...) {
			t.Errorf("args lack %v: %v", want, args)
		}
	}
	if args[len(args)-1] != "/w/thumb.jpg" {
		t.Errorf("last arg = %q", args[len(args)-1])
	}
	p.Interlaced = true
	if j := strings.Join(ThumbArgs("/s/in.mov", "/w/thumb.jpg", p), " "); !strings.Contains(j, "-vf bwdif=mode=send_frame,thumbnail=n=120,") {
		t.Errorf("interlaced thumbnail not deinterlaced: %s", j)
	}
}

// The panel's label: the rung's name, unless a small source left the
// output short of its box both ways; then its real short side.
func TestRenditionLabel(t *testing.T) {
	for _, c := range []struct {
		r    Rendition
		want string
	}{
		{Rendition{Name: "1080", Width: 1920, Height: 800}, "1080p"},
		{Rendition{Name: "1080", Width: 608, Height: 1080}, "1080p"},
		{Rendition{Name: "360", Width: 640, Height: 360}, "360p"},
		{Rendition{Name: "360", Width: 320, Height: 180}, "180p"},
		{Rendition{Name: "360", Width: 180, Height: 320}, "180p"},
		{Rendition{Name: "999", Width: 10, Height: 10}, "999p"},
	} {
		if got := c.r.Label(); got != c.want {
			t.Errorf("%+v.Label() = %q, want %q", c.r, got, c.want)
		}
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

func TestPackageArgs(t *testing.T) {
	in := PackageInput{InDir: "/in", OutDir: "/out", Lang: "pol", HasAudio: true,
		Rungs: []Rendition{{Name: "1080", Width: 1920, Height: 800}, {Name: "360", Width: 640, Height: 266}}}
	args := PackageArgs(in)
	for _, want := range [][]string{
		{"in=/in/v1080.mp4,stream=video,init_segment=/out/v1080/init.mp4,segment_template=/out/v1080/$Number$.m4s,playlist_name=v1080/index.m3u8"},
		{"in=/in/v360.mp4,stream=video,init_segment=/out/v360/init.mp4,segment_template=/out/v360/$Number$.m4s,playlist_name=v360/index.m3u8"},
		{"in=/in/audio.mp4,stream=audio,init_segment=/out/audio/init.mp4,segment_template=/out/audio/$Number$.m4s,playlist_name=audio/index.m3u8,hls_group_id=audio,hls_name=main,language=pol"},
		{"--segment_duration", "6"},
		{"--default_language", "pol"},
		{"--generate_static_live_mpd"},
		{"--hls_master_playlist_output", "/out/master.m3u8"},
		{"--mpd_output", "/out/manifest.mpd"},
	} {
		if !contains(args, want...) {
			t.Errorf("args lack %v: %v", want, args)
		}
	}
	in.HasAudio = false
	if j := strings.Join(PackageArgs(in), " "); strings.Contains(j, "stream=audio") {
		t.Errorf("no-audio source packages audio: %s", j)
	}
	for _, c := range []string{CodePackaging, CodeStreamCheck} {
		if Permanent(c) {
			t.Errorf("%s must be retryable", c)
		}
	}
	if LegacyStreamDir != "stream" {
		t.Errorf("LegacyStreamDir = %q", LegacyStreamDir)
	}
}

func TestPackageArgs_Subtitles(t *testing.T) {
	in := PackageInput{InDir: "/in", OutDir: "/out", Lang: "pol", HasAudio: true,
		Rungs:     []Rendition{{Name: "360", Width: 640, Height: 360}},
		Subtitles: []TextTrack{{Lang: "pl", File: "/w/sub-pl.vtt"}, {Lang: "en", File: "/w/sub-en.vtt"}}}
	args := PackageArgs(in)
	for _, want := range [][]string{
		{"in=/w/sub-pl.vtt,stream=text,segment_template=/out/text-pl/$Number$.vtt,playlist_name=text-pl/index.m3u8,hls_group_id=text,hls_name=Polski,language=pol"},
		{"in=/w/sub-en.vtt,stream=text,segment_template=/out/text-en/$Number$.vtt,playlist_name=text-en/index.m3u8,hls_group_id=text,hls_name=English,language=eng"},
		{"--default_text_language", "zxx"},
	} {
		if !contains(args, want...) {
			t.Errorf("args lack %v: %v", want, args)
		}
	}
	in.Subtitles = nil
	if j := strings.Join(PackageArgs(in), " "); strings.Contains(j, "stream=text") || strings.Contains(j, "default_text_language") {
		t.Errorf("no subtitles, yet: %s", j)
	}
	if TextDir("pl") != "text-pl" {
		t.Errorf("TextDir = %q", TextDir("pl"))
	}
}

func TestStreamDirName(t *testing.T) {
	if got := StreamDirName(1); got != "stream-1" {
		t.Errorf("StreamDirName(1) = %q", got)
	}
	if got := StreamDirName(42); got != "stream-42" || !ValidStreamDir(got) {
		t.Errorf("StreamDirName(42) = %q", got)
	}
}

// The names nginx serves (deploy/nginx/vod.conf) and the database allows.
func TestValidStreamDir(t *testing.T) {
	for _, ok := range []string{"stream", "stream-1", "stream-10", "stream-999999999"} {
		if !ValidStreamDir(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"stream-0", "stream-01", "stream-1000000000", "stream.old-1", "stream-", "stream-1/x",
		"..", "_check", "", "Stream", "stream-1 ", "v1080"} {
		if ValidStreamDir(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestIsStaleStreamDir(t *testing.T) {
	for _, ok := range []string{"stream.old-1", "stream.old-12"} {
		if !IsStaleStreamDir(ok) {
			t.Errorf("%q not stale", ok)
		}
	}
	for _, bad := range []string{"stream", "stream-1", "stream.old-", "stream.old-x", "stream.old-1/x"} {
		if IsStaleStreamDir(bad) {
			t.Errorf("%q stale", bad)
		}
	}
}
