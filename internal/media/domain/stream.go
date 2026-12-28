package domain

import (
	"bufio"
	"encoding/xml"
	"fmt"
	"io/fs"
	"math"
	"path"
	"strconv"
	"strings"
)

// StreamWant is what a packaged stream must hold.
type StreamWant struct {
	Renditions []Rendition
	HasAudio   bool
	VideoMS    int64 // the rungs' length
	AudioMS    int64 // audio.mp4's length
	Subtitles  []TextWant
}

// TextWant is one subtitle track a stream must hold.
type TextWant struct {
	Lang      string // site locale, e.g. "pl"
	LastEndMS int64  // where its last cue ends
}

// textSegmentMS is the packager's segment length: a subtitle track ends on
// the segment boundary after its last cue.
const textSegmentMS = 6000

// StreamFiles names one stream's init and first and last segments, for a
// read with FFprobe. Paths are relative to the stream directory.
type StreamFiles struct {
	Name, Init, First, Last string
}

// streamSlackMS is how far a playlist's length may be from the media's.
const streamSlackMS = 1000

// CheckStream checks a packaged stream (PackageArgs' layout) before it
// is published: the HLS master and media playlists, the DASH manifest and
// every segment they name. A failure is a *Rejection with CodeStreamCheck
// naming the file.
func CheckStream(fsys fs.FS, want StreamWant) ([]StreamFiles, error) {
	variants, audio, subs, err := readMaster(fsys)
	if err != nil {
		return nil, err
	}
	if len(variants) != len(want.Renditions) {
		return nil, bad("master.m3u8", fmt.Sprintf("%d variants, want %d", len(variants), len(want.Renditions)))
	}
	switch {
	case want.HasAudio && audio == "":
		return nil, bad("master.m3u8", "no audio group")
	case !want.HasAudio && audio != "":
		return nil, bad("master.m3u8", "audio group for a source without audio")
	}
	if len(subs) != len(want.Subtitles) {
		return nil, bad("master.m3u8", fmt.Sprintf("%d subtitle tracks, want %d", len(subs), len(want.Subtitles)))
	}
	for _, t := range want.Subtitles {
		if lang, ok := subs[TextDir(t.Lang)+"/index.m3u8"]; !ok || lang != t.Lang {
			return nil, bad("master.m3u8", "no subtitles "+t.Lang)
		}
	}
	type media struct {
		name, playlist string
		lengthMS       int64
		w, h           int
	}
	var streams []media
	for _, r := range want.Renditions {
		name := "v" + r.Name
		res, ok := variants[name+"/index.m3u8"]
		if !ok {
			return nil, bad("master.m3u8", "no variant "+name)
		}
		if res != fmt.Sprintf("%dx%d", r.Width, r.Height) {
			return nil, bad("master.m3u8", fmt.Sprintf("%s is %s, want %dx%d", name, res, r.Width, r.Height))
		}
		streams = append(streams, media{name, name + "/index.m3u8", want.VideoMS, r.Width, r.Height})
	}
	if want.HasAudio {
		streams = append(streams, media{name: path.Dir(audio), playlist: audio, lengthMS: want.AudioMS})
	}
	reps, err := readMPD(fsys)
	if err != nil {
		return nil, err
	}
	if n := len(streams) + len(want.Subtitles); len(reps) != n {
		return nil, bad("manifest.mpd", fmt.Sprintf("%d representations, want %d", len(reps), n))
	}
	var out []StreamFiles
	for _, m := range streams {
		f, n, err := checkPlaylist(fsys, m.playlist, m.lengthMS)
		if err != nil {
			return nil, err
		}
		f.Name = m.name
		rep, ok := reps[m.name]
		switch {
		case !ok:
			return nil, bad("manifest.mpd", "no representation for "+m.name)
		case m.w != 0 && (rep.w != m.w || rep.h != m.h):
			return nil, bad("manifest.mpd", fmt.Sprintf("%s is %dx%d, want %dx%d", m.name, rep.w, rep.h, m.w, m.h))
		case rep.segments != n:
			return nil, bad("manifest.mpd", fmt.Sprintf("%s has %d segments, the playlist %d", m.name, rep.segments, n))
		}
		out = append(out, f)
	}
	for _, t := range want.Subtitles {
		if err := checkText(fsys, t, want.VideoMS, reps); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkText checks one subtitle track: its playlist, segments and DASH
// representation. Its segments are not probed.
func checkText(fsys fs.FS, t TextWant, videoMS int64, reps map[string]mpdRep) error {
	dir := TextDir(t.Lang)
	playlist := dir + "/index.m3u8"
	if t.LastEndMS > videoMS+streamSlackMS {
		return bad(playlist, fmt.Sprintf("last cue at %d ms, the video %d ms", t.LastEndMS, videoMS))
	}
	pl, err := readPlaylist(fsys, playlist)
	if err != nil {
		return err
	}
	switch {
	case len(pl.segs) == 0:
		return bad(playlist, "no segments")
	case !pl.ended:
		return bad(playlist, "no #EXT-X-ENDLIST")
	case pl.ms < t.LastEndMS:
		return bad(playlist, fmt.Sprintf("lasts %d ms, the last cue ends at %d ms", pl.ms, t.LastEndMS))
	case pl.ms > max(videoMS, t.LastEndMS)+textSegmentMS+streamSlackMS:
		return bad(playlist, fmt.Sprintf("lasts %d ms, the video %d ms", pl.ms, videoMS))
	}
	for _, p := range pl.segs {
		if st, err := fs.Stat(fsys, p); err != nil || st.Size() == 0 {
			return bad(p, "missing or empty")
		}
	}
	rep, ok := reps[dir]
	switch {
	case !ok:
		return bad("manifest.mpd", "no representation for "+dir)
	case rep.segments != len(pl.segs):
		return bad("manifest.mpd", fmt.Sprintf("%s has %d segments, the playlist %d", dir, rep.segments, len(pl.segs)))
	}
	return nil
}

func bad(file, why string) error {
	return &Rejection{Code: CodeStreamCheck, Detail: file + ": " + why}
}

// readMaster returns the variants (playlist URI → RESOLUTION), the
// audio group's playlist URI and the subtitle tracks (URI → LANGUAGE).
func readMaster(fsys fs.FS) (map[string]string, string, map[string]string, error) {
	b, err := fs.ReadFile(fsys, "master.m3u8")
	if err != nil {
		return nil, "", nil, bad("master.m3u8", "missing")
	}
	variants, subs := map[string]string{}, map[string]string{}
	var audio, pending string
	inf := false
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			pending, inf = attr(line, "RESOLUTION"), true
		case strings.HasPrefix(line, "#EXT-X-MEDIA:") && attr(line, "TYPE") == "AUDIO":
			audio = attr(line, "URI")
		case strings.HasPrefix(line, "#EXT-X-MEDIA:") && attr(line, "TYPE") == "SUBTITLES":
			subs[attr(line, "URI")] = attr(line, "LANGUAGE")
		case line == "" || strings.HasPrefix(line, "#"):
		case inf:
			variants[line], inf = pending, false
		}
	}
	return variants, audio, subs, nil
}

// attr reads KEY=value or KEY="value" from an HLS tag line.
func attr(line, key string) string {
	_, rest, _ := strings.Cut(line, ":")
	for rest != "" {
		var k, v string
		k, rest, _ = strings.Cut(rest, "=")
		if strings.HasPrefix(rest, `"`) {
			v, rest, _ = strings.Cut(rest[1:], `"`)
			rest = strings.TrimPrefix(rest, ",")
		} else {
			v, rest, _ = strings.Cut(rest, ",")
		}
		if k == key {
			return v
		}
	}
	return ""
}

type playlistInfo struct {
	init  string
	segs  []string
	ms    int64
	ended bool
}

// readPlaylist reads a media playlist: its init segment, segments (paths
// relative to the stream directory) and length.
func readPlaylist(fsys fs.FS, playlist string) (playlistInfo, error) {
	var pl playlistInfo
	b, err := fs.ReadFile(fsys, playlist)
	if err != nil {
		return pl, bad(playlist, "missing")
	}
	dir := path.Dir(playlist)
	var total float64
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			pl.init = path.Join(dir, attr(line, "URI"))
		case strings.HasPrefix(line, "#EXTINF:"):
			d, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			v, err := strconv.ParseFloat(d, 64)
			if err != nil {
				return pl, bad(playlist, "bad "+line)
			}
			total += v
		case line == "#EXT-X-ENDLIST":
			pl.ended = true
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			pl.segs = append(pl.segs, path.Join(dir, line))
		}
	}
	pl.ms = int64(math.Round(total * 1000))
	return pl, nil
}

// checkPlaylist checks one media playlist and returns its files and the
// number of segments.
func checkPlaylist(fsys fs.FS, playlist string, lengthMS int64) (StreamFiles, int, error) {
	pl, err := readPlaylist(fsys, playlist)
	f := StreamFiles{Init: pl.init}
	switch {
	case err != nil:
		return f, 0, err
	case f.Init == "":
		return f, 0, bad(playlist, "no #EXT-X-MAP")
	case len(pl.segs) == 0:
		return f, 0, bad(playlist, "no segments")
	case !pl.ended:
		return f, 0, bad(playlist, "no #EXT-X-ENDLIST")
	}
	if pl.ms < lengthMS-streamSlackMS || pl.ms > lengthMS+streamSlackMS {
		return f, 0, bad(playlist, fmt.Sprintf("lasts %d ms, the media %d ms", pl.ms, lengthMS))
	}
	for _, p := range append([]string{f.Init}, pl.segs...) {
		if st, err := fs.Stat(fsys, p); err != nil || st.Size() == 0 {
			return f, 0, bad(p, "missing or empty")
		}
	}
	f.First, f.Last = pl.segs[0], pl.segs[len(pl.segs)-1]
	return f, len(pl.segs), nil
}

type mpdRep struct {
	w, h, segments int
}

type mpdTemplate struct {
	Media    string `xml:"media,attr"`
	Timeline []struct {
		R int `xml:"r,attr"`
	} `xml:"SegmentTimeline>S"`
}

// readMPD returns the representations by stream directory (from the
// segment template's media path), with their size and segment count.
func readMPD(fsys fs.FS) (map[string]mpdRep, error) {
	b, err := fs.ReadFile(fsys, "manifest.mpd")
	if err != nil {
		return nil, bad("manifest.mpd", "missing")
	}
	var doc struct {
		Sets []struct {
			Width    int          `xml:"width,attr"`
			Height   int          `xml:"height,attr"`
			Template *mpdTemplate `xml:"SegmentTemplate"`
			Reps     []struct {
				Width    int          `xml:"width,attr"`
				Height   int          `xml:"height,attr"`
				Template *mpdTemplate `xml:"SegmentTemplate"`
			} `xml:"Representation"`
		} `xml:"Period>AdaptationSet"`
	}
	if err := xml.Unmarshal(b, &doc); err != nil {
		return nil, bad("manifest.mpd", "not XML: "+err.Error())
	}
	out := map[string]mpdRep{}
	for _, set := range doc.Sets {
		for _, r := range set.Reps {
			t := r.Template
			if t == nil {
				t = set.Template
			}
			if t == nil {
				return nil, bad("manifest.mpd", "representation without a segment template")
			}
			n := 0
			for _, s := range t.Timeline {
				if s.R < 0 {
					return nil, bad("manifest.mpd", "open-ended segment repeat")
				}
				n += 1 + s.R
			}
			rep := mpdRep{w: r.Width, h: r.Height, segments: n}
			if rep.w == 0 {
				rep.w, rep.h = set.Width, set.Height
			}
			out[path.Dir(t.Media)] = rep
		}
	}
	return out, nil
}
