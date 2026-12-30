package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// JobState is the state of one encoding attempt of an asset.
type JobState string

const (
	JobQueued    JobState = "queued"
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

// Job is one encoding attempt. An asset has at most one active job.
type Job struct {
	ID              string
	AssetID         string
	State           JobState
	Progress        float64 // 0..1
	ETASeconds      int     // 0: unknown
	ErrorCode       string  // one of the Code* constants when failed or cancelled
	ErrorDetail     string  // technical detail: sizes, ffmpeg's stderr tail
	CancelRequested bool
	Interruptions   int       // how often the lease ran out
	LeaseUntil      time.Time // while running: when the encoder's lease ends
	CreatedAt       time.Time
	StartedAt       time.Time
	FinishedAt      time.Time
}

// ErrJobState: the job is not in a state that allows the action.
var ErrJobState = errors.New("media: job state does not allow this")

// Rendition is one encoded rung of an asset.
type Rendition struct {
	Name          string
	Width, Height int
	BitrateK      int
}

// Label is the quality shown in the panel: the rung's name, or the real
// short side when a small source left the output short of the rung's box
// both ways (no upscaling).
func (r Rendition) Label() string {
	for _, l := range ladder {
		if l.Name == r.Name && r.Width < l.BoxW && r.Height < l.BoxH {
			return strconv.Itoa(min(r.Width, r.Height)) + "p"
		}
	}
	return r.Name + "p"
}

// Active reports whether the job still waits or runs.
func (j Job) Active() bool { return j.State == JobQueued || j.State == JobRunning }

// Error codes of failed and cancelled jobs. The panel translates them.
const (
	CodeUnreadable  = "unreadable"
	CodeNoVideo     = "no_video"
	CodeEmpty       = "empty"
	CodeTooSmall    = "too_small"
	CodeHDR         = "hdr"
	CodeNoSpace     = "no_space"
	CodeInterrupted = "interrupted"
	CodeFFmpeg      = "ffmpeg"
	CodeOutputCheck = "output_check"
	CodeStalled     = "stalled"
	CodePackaging   = "packaging"
	CodeStreamCheck = "stream_check"
	CodeCancelled   = "cancelled"
	// A ready recording's encoded files are gone: only a reencode helps.
	CodeFilesMissing = "files_missing"
)

// Permanent reports whether retrying cannot help: the file itself is the
// problem (another file is needed), or a ready recording's encoded files
// are gone (vod media:reencode encodes it again).
func Permanent(code string) bool {
	switch code {
	case CodeUnreadable, CodeNoVideo, CodeEmpty, CodeTooSmall, CodeHDR, CodeFilesMissing:
		return true
	}
	return false
}

// Rejection is a source file the pipeline will not encode.
type Rejection struct {
	Code   string
	Detail string
}

func (r *Rejection) Error() string {
	if r.Detail == "" {
		return "media: rejected: " + r.Code
	}
	return "media: rejected: " + r.Code + " (" + r.Detail + ")"
}

// Probe is what the pipeline needs to know about a source file.
type Probe struct {
	DurationMS    int64  // the container's, the longest stream
	VideoMS       int64  // the picture's own; DurationMS when unknown
	Width, Height int    // as displayed, after pixel shape and rotation
	SAR           string // pixel shape "N:M" when not square, else ""
	FrameRate     string // ffprobe r_frame_rate, e.g. "30000/1001"
	Interlaced    bool
	HasAudio      bool
	HDR           bool
}

type ffprobeOut struct {
	Format struct {
		Duration   string `json:"duration"`
		FormatName string `json:"format_name"`
	} `json:"format"`
	Streams []struct {
		CodecType     string `json:"codec_type"`
		Width         int    `json:"width"`
		Height        int    `json:"height"`
		RFrameRate    string `json:"r_frame_rate"`
		AvgFrameRate  string `json:"avg_frame_rate"`
		SAR           string `json:"sample_aspect_ratio"`
		Duration      string `json:"duration"`
		FieldOrder    string `json:"field_order"`
		ColorTransfer string `json:"color_transfer"`
		Disposition   struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		Tags struct {
			Rotate   string `json:"rotate"`
			Duration string `json:"DURATION"` // Matroska's per-stream length
		} `json:"tags"`
		SideData []struct {
			Rotation *int `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
}

// demuxers are the ffprobe demuxer names of the containers on the upload
// list; format_name lists a demuxer's names ("mov,mp4,m4a,3gp,3g2,mj2").
// Anything else (a playlist, an image sequence) is not opened.
var demuxers = map[string]bool{"mov": true, "mp4": true, "matroska": true, "webm": true, "mxf": true, "avi": true}

func knownFormat(name string) bool {
	for _, n := range strings.Split(name, ",") {
		if demuxers[n] {
			return true
		}
	}
	return false
}

// ParseProbe reads the JSON of
// ffprobe -v error -print_format json -show_format -show_streams.
func ParseProbe(data []byte) (Probe, error) {
	var out ffprobeOut
	if err := json.Unmarshal(data, &out); err != nil {
		return Probe{}, &Rejection{Code: CodeUnreadable}
	}
	if !knownFormat(out.Format.FormatName) {
		return Probe{}, &Rejection{Code: CodeUnreadable, Detail: "format " + out.Format.FormatName}
	}
	var p Probe
	video := false
	for _, s := range out.Streams {
		switch s.CodecType {
		case "audio":
			p.HasAudio = true
		case "video":
			if video || s.Disposition.AttachedPic == 1 { // cover art is not the picture
				continue
			}
			video = true
			p.Width, p.Height = s.Width, s.Height
			if n, d, ok := ratio(s.SAR); ok && n != d {
				p.SAR = s.SAR
				p.Width = int(math.Round(float64(p.Width)*n/d/2)) * 2
			}
			p.VideoMS = millis(s.Duration)
			if p.VideoMS == 0 {
				p.VideoMS = clockMillis(s.Tags.Duration)
			}
			switch s.FieldOrder {
			case "tt", "bb", "tb", "bt":
				p.Interlaced = true
			}
			p.FrameRate = frameRate(s.RFrameRate, s.AvgFrameRate)
			if rn, rd, ok := ratio(s.RFrameRate); ok && p.Interlaced {
				// r_frame_rate may be the field rate: twice avg_frame_rate
				if an, ad, ok := ratio(s.AvgFrameRate); ok && math.Abs(rn/rd-2*an/ad) < 0.01 {
					p.FrameRate = s.AvgFrameRate
				}
			}
			switch s.ColorTransfer {
			case "smpte2084", "arib-std-b67":
				p.HDR = true
			}
			rot, _ := strconv.Atoi(s.Tags.Rotate)
			for _, sd := range s.SideData {
				if sd.Rotation != nil {
					rot = *sd.Rotation
				}
			}
			if r := ((rot % 360) + 360) % 360; r == 90 || r == 270 {
				p.Width, p.Height = p.Height, p.Width
			}
		}
	}
	if !video {
		return Probe{}, &Rejection{Code: CodeNoVideo}
	}
	p.DurationMS = millis(out.Format.Duration)
	if p.VideoMS == 0 {
		p.VideoMS = p.DurationMS
	}
	return p, nil
}

func millis(sec string) int64 {
	if d, err := strconv.ParseFloat(sec, 64); err == nil && d > 0 {
		return int64(math.Round(d * 1000))
	}
	return 0
}

// clockMillis parses Matroska's "HH:MM:SS.nnnnnnnnn".
func clockMillis(c string) int64 {
	parts := strings.Split(c, ":")
	if len(parts) != 3 {
		return 0
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	sec, err3 := strconv.ParseFloat(parts[2], 64)
	if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || sec < 0 {
		return 0
	}
	return int64(h)*3_600_000 + int64(m)*60_000 + int64(math.Round(sec*1000))
}

// ratio parses ffprobe's "N/D" or "N:D" with both parts positive.
func ratio(s string) (n, d float64, ok bool) {
	a, b, found := strings.Cut(strings.Replace(s, ":", "/", 1), "/")
	if !found {
		return 0, 0, false
	}
	n, err1 := strconv.ParseFloat(a, 64)
	d, err2 := strconv.ParseFloat(b, 64)
	if err1 != nil || err2 != nil || n <= 0 || d <= 0 {
		return 0, 0, false
	}
	return n, d, true
}

// frameRate picks the rate fed to fps=. r_frame_rate is sometimes a time
// base (90000/1) rather than a rate; anything above 60 is capped there,
// and a source with no usable rate gets the PAL default.
func frameRate(r, avg string) string {
	rn, rd, rok := ratio(r)
	an, ad, aok := ratio(avg)
	switch {
	case rok && rn/rd <= 60:
		return r
	case aok && an/ad <= 60:
		return avg
	case rok || aok:
		return "60/1"
	}
	return "25/1"
}

// Validate rejects sources the pipeline does not encode.
func (p Probe) Validate() error {
	if p.DurationMS < 1000 {
		return &Rejection{Code: CodeEmpty}
	}
	short, long := min(p.Width, p.Height), max(p.Width, p.Height)
	if short < 180 || long < 320 {
		return &Rejection{Code: CodeTooSmall, Detail: fmt.Sprintf("%dx%d", p.Width, p.Height)}
	}
	if p.HDR {
		return &Rejection{Code: CodeHDR}
	}
	return nil
}

// Rung is one quality of the ladder: the source is fitted into its box.
type Rung struct {
	Name       string // "1080", also the output file v<Name>.mp4
	BoxW, BoxH int
	BitrateK   int
}

var ladder = []Rung{
	{"1080", 1920, 1080, 5000},
	{"720", 1280, 720, 2800},
	{"480", 854, 480, 1200},
	{"360", 640, 360, 600},
}

// AudioBitrateK is the bitrate of the shared AAC track.
const AudioBitrateK = 128

// Ladder lists the rungs for a w×h source, largest first: a rung is kept
// when the source reaches its box in either dimension (no upscaling);
// the smallest rung is always kept.
func Ladder(w, h int) []Rung {
	var out []Rung
	for _, r := range ladder {
		if w >= r.BoxW || h >= r.BoxH {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		out = append(out, ladder[len(ladder)-1])
	}
	return out
}

// EstimateBytes is the expected size of the encoded rungs and audio, with
// a 10% margin.
func EstimateBytes(durationMS int64, rungs []Rung, hasAudio bool) int64 {
	kbps := 0
	for _, r := range rungs {
		kbps += r.BitrateK
	}
	if hasAudio {
		kbps += AudioBitrateK
	}
	return int64(float64(durationMS) / 1000 * float64(kbps) * 1000 / 8 * 1.1)
}

// EncodeInput is one encoding run.
type EncodeInput struct {
	Src, OutDir string
	Preset      string
	AudioLang   string // ISO 639-2, e.g. "pol"
	Probe       Probe
	Rungs       []Rung
}

// RungFile is the output file name of a rung.
func RungFile(r Rung) string { return "v" + r.Name + ".mp4" }

// Output file names next to the rungs.
const (
	AudioFile = "audio.mp4"
	ThumbFile = "thumb.jpg"
)

// EncodeArgs are ffmpeg's arguments (without the program name) for all
// rungs and the audio track in one pass. Progress goes to stdout.
func EncodeArgs(in EncodeInput) []string {
	var g strings.Builder
	fmt.Fprintf(&g, "[0:v]%sfps=%s,setsar=1,split=%d", prepare(in.Probe), in.Probe.FrameRate, len(in.Rungs))
	for i := range in.Rungs {
		fmt.Fprintf(&g, "[s%d]", i)
	}
	for i, r := range in.Rungs {
		fmt.Fprintf(&g, ";[s%d]%s,setsar=1[v%d]", i, fit(r.BoxW, r.BoxH), i)
	}
	args := []string{"-hide_banner", "-nostdin", "-y", "-progress", "pipe:1", "-nostats", "-protocol_whitelist", "file", "-i", in.Src, "-filter_complex", g.String()}
	for i, r := range in.Rungs {
		args = append(args,
			"-map", fmt.Sprintf("[v%d]", i),
			"-c:v", "libx264", "-preset", in.Preset, "-profile:v", "high", "-pix_fmt", "yuv420p",
			"-force_key_frames", "expr:gte(t,n_forced*2)", "-sc_threshold", "0",
			"-b:v", fmt.Sprintf("%dk", r.BitrateK),
			"-maxrate", fmt.Sprintf("%dk", r.BitrateK*107/100),
			"-bufsize", fmt.Sprintf("%dk", r.BitrateK*2),
			"-an", filepath.Join(in.OutDir, RungFile(r)))
	}
	if in.Probe.HasAudio {
		args = append(args,
			"-map", "0:a:0", "-c:a", "aac", "-b:a", fmt.Sprintf("%dk", AudioBitrateK), "-ar", "48000", "-ac", "2",
			"-metadata:s:a:0", "language="+in.AudioLang, "-vn", filepath.Join(in.OutDir, AudioFile))
	}
	return args
}

// prepare deinterlaces and makes the pixels square, before any frame rate
// change or fitting; it ends with a comma when not empty.
func prepare(p Probe) string {
	var f string
	if p.Interlaced {
		f += "bwdif=mode=send_frame,"
	}
	if p.SAR != "" {
		f += "scale=w=trunc(iw*sar/2)*2:h=ih,"
	}
	return f
}

// fit scales into a w×h box, never larger than the source. The comma in
// min() is escaped for the filter graph.
func fit(w, h int) string {
	return fmt.Sprintf(`scale=w=min(%d\,iw):h=min(%d\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2`, w, h)
}

// ThumbArgs are ffmpeg's arguments for one representative frame taken
// from 10% into the recording.
func ThumbArgs(src, out string, p Probe) []string {
	at := strconv.FormatFloat(float64(p.DurationMS)/10000, 'f', 3, 64)
	vf := "thumbnail=n=120,scale=w=trunc(iw*sar/2)*2:h=ih," + fit(1280, 720) + ",setsar=1"
	if p.Interlaced {
		vf = "bwdif=mode=send_frame," + vf
	}
	return []string{"-hide_banner", "-nostdin", "-y", "-ss", at, "-protocol_whitelist", "file", "-i", src,
		"-vf", vf, "-frames:v", "1", "-q:v", "3", out}
}

// PresetAllowed reports whether p is an accepted x264 preset.
func PresetAllowed(p string) bool {
	switch p {
	case "veryfast", "faster", "fast", "medium", "slow":
		return true
	}
	return false
}

// AudioLang maps the site locale to the audio track's ISO 639-2 code.
func AudioLang(locale string) string { return LangCode(locale) }

// LegacyStreamDir is the stream directory of recordings packaged before
// versioned directories (S5 PR 2); newer ones publish StreamDirName(n).
const LegacyStreamDir = "stream"

// StreamDirName is the n-th packaged stream's directory next to the rungs.
func StreamDirName(n int) string { return LegacyStreamDir + "-" + strconv.Itoa(n) }

// maxStreamSeqDigits matches the database check and nginx's pattern.
const maxStreamSeqDigits = 9

// ValidStreamDir: "stream" or "stream-<n>", n of 1-9 digits without a
// leading zero; nothing else is a stream directory.
func ValidStreamDir(s string) bool {
	if s == LegacyStreamDir {
		return true
	}
	n, ok := strings.CutPrefix(s, LegacyStreamDir+"-")
	return ok && len(n) <= maxStreamSeqDigits && n != "" && n[0] != '0' && allDigits(n)
}

// IsStaleStreamDir: "stream.old-<n>", left over by PR 1's in-place swap.
func IsStaleStreamDir(s string) bool {
	n, ok := strings.CutPrefix(s, LegacyStreamDir+".old-")
	return ok && n != "" && allDigits(n)
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// PackageInput is one packaging run: the rungs and audio.mp4 in InDir
// become CMAF segments and HLS + DASH manifests in OutDir.
type PackageInput struct {
	InDir, OutDir string
	Lang          string // ISO 639-2, e.g. "pol"
	Rungs         []Rendition
	HasAudio      bool
	Subtitles     []TextTrack
}

// TextTrack is one language's subtitles for packaging.
type TextTrack struct {
	Lang string // site locale, e.g. "pl"
	File string // the .vtt file, outside OutDir
}

// TextDir is a subtitle track's directory in the stream.
func TextDir(lang string) string { return "text-" + lang }

// PackageArgs are Shaka Packager's arguments (without the program name):
// 6 s segments, one set for HLS and DASH (S0 spike).
func PackageArgs(in PackageInput) []string {
	stream := func(file, kind, name string) string {
		return fmt.Sprintf("in=%s,stream=%s,init_segment=%s,segment_template=%s,playlist_name=%s/index.m3u8",
			path.Join(in.InDir, file), kind, path.Join(in.OutDir, name, "init.mp4"),
			path.Join(in.OutDir, name, "$Number$.m4s"), name)
	}
	var args []string
	for _, r := range in.Rungs {
		args = append(args, stream("v"+r.Name+".mp4", "video", "v"+r.Name))
	}
	if in.HasAudio {
		args = append(args, stream(AudioFile, "audio", "audio")+",hls_group_id=audio,hls_name=main,language="+in.Lang)
	}
	for _, t := range in.Subtitles {
		dir := TextDir(t.Lang)
		args = append(args, fmt.Sprintf("in=%s,stream=text,segment_template=%s,playlist_name=%s/index.m3u8,hls_group_id=text,hls_name=%s,language=%s",
			t.File, path.Join(in.OutDir, dir, "$Number$.vtt"), dir, SubtitleName(t.Lang), LangCode(t.Lang)))
	}
	if len(in.Subtitles) > 0 {
		// No track is on by default ("zxx": no linguistic content); the player decides.
		args = append(args, "--default_text_language", "zxx")
	}
	return append(args, "--segment_duration", "6", "--default_language", in.Lang, "--generate_static_live_mpd",
		"--hls_master_playlist_output", path.Join(in.OutDir, "master.m3u8"),
		"--mpd_output", path.Join(in.OutDir, "manifest.mpd"))
}
