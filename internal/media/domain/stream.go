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
}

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
	variants, audio, err := readMaster(fsys)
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
	if len(reps) != len(streams) {
		return nil, bad("manifest.mpd", fmt.Sprintf("%d representations, want %d", len(reps), len(streams)))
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
	return out, nil
}

func bad(file, why string) error {
	return &Rejection{Code: CodeStreamCheck, Detail: file + ": " + why}
}

// readMaster returns the variants (playlist URI → RESOLUTION) and the
// audio group's playlist URI.
func readMaster(fsys fs.FS) (map[string]string, string, error) {
	b, err := fs.ReadFile(fsys, "master.m3u8")
	if err != nil {
		return nil, "", bad("master.m3u8", "missing")
	}
	variants := map[string]string{}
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
		case line == "" || strings.HasPrefix(line, "#"):
		case inf:
			variants[line], inf = pending, false
		}
	}
	return variants, audio, nil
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

// checkPlaylist checks one media playlist and returns its files and the
// number of segments.
func checkPlaylist(fsys fs.FS, playlist string, lengthMS int64) (StreamFiles, int, error) {
	b, err := fs.ReadFile(fsys, playlist)
	if err != nil {
		return StreamFiles{}, 0, bad(playlist, "missing")
	}
	dir := path.Dir(playlist)
	var f StreamFiles
	var segs []string
	var total float64
	ended := false
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			f.Init = path.Join(dir, attr(line, "URI"))
		case strings.HasPrefix(line, "#EXTINF:"):
			d, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			s, err := strconv.ParseFloat(d, 64)
			if err != nil {
				return f, 0, bad(playlist, "bad "+line)
			}
			total += s
		case line == "#EXT-X-ENDLIST":
			ended = true
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			segs = append(segs, path.Join(dir, line))
		}
	}
	switch {
	case f.Init == "":
		return f, 0, bad(playlist, "no #EXT-X-MAP")
	case len(segs) == 0:
		return f, 0, bad(playlist, "no segments")
	case !ended:
		return f, 0, bad(playlist, "no #EXT-X-ENDLIST")
	}
	if ms := int64(math.Round(total * 1000)); ms < lengthMS-streamSlackMS || ms > lengthMS+streamSlackMS {
		return f, 0, bad(playlist, fmt.Sprintf("lasts %d ms, the media %d ms", ms, lengthMS))
	}
	for _, p := range append([]string{f.Init}, segs...) {
		if st, err := fs.Stat(fsys, p); err != nil || st.Size() == 0 {
			return f, 0, bad(p, "missing or empty")
		}
	}
	f.First, f.Last = segs[0], segs[len(segs)-1]
	return f, len(segs), nil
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
