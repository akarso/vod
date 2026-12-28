package domain

// testdata/stream/{av,video} are the manifests and playlists Shaka
// Packager v3.9.3 wrote for a 7 s 640x360 clip (with and without audio),
// with PackageArgs' flags; testdata/stream/subs the same clip with audio
// and pl + en subtitles (cues 1-3 s and 6.5-7.5 s). The segments are not
// kept: streamFS adds one-byte stand-ins, which is all CheckStream reads
// of them.

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func streamFS(t *testing.T, name string) fstest.MapFS {
	t.Helper()
	root := path.Join("testdata/stream", name)
	m := fstest.MapFS{}
	err := fs.WalkDir(os.DirFS(root), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(os.DirFS(root), p)
		if err != nil {
			return err
		}
		m[p] = &fstest.MapFile{Data: b}
		if path.Base(p) == "index.m3u8" {
			stand := []string{"init.mp4", "1.m4s", "2.m4s"}
			if strings.HasPrefix(p, "text-") {
				stand = []string{"1.vtt", "2.vtt"}
			}
			for _, f := range stand {
				m[path.Join(path.Dir(p), f)] = &fstest.MapFile{Data: []byte("x")}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var want360 = StreamWant{Renditions: []Rendition{{Name: "360", Width: 640, Height: 360}}, HasAudio: true, VideoMS: 7000, AudioMS: 7000}

func TestCheckStream_OK(t *testing.T) {
	files, err := CheckStream(streamFS(t, "av"), want360)
	if err != nil {
		t.Fatal(err)
	}
	want := []StreamFiles{
		{Name: "v360", Init: "v360/init.mp4", First: "v360/1.m4s", Last: "v360/2.m4s"},
		{Name: "audio", Init: "audio/init.mp4", First: "audio/1.m4s", Last: "audio/2.m4s"},
	}
	if !slices.Equal(files, want) {
		t.Fatalf("files = %+v, want %+v", files, want)
	}
}

func TestCheckStream_Fails(t *testing.T) {
	edit := func(f string, change func(string) string) func(fstest.MapFS) {
		return func(m fstest.MapFS) { m[f] = &fstest.MapFile{Data: []byte(change(string(m[f].Data)))} }
	}
	for name, c := range map[string]struct {
		break_ func(fstest.MapFS)
		want   StreamWant
		file   string // named in the detail
	}{
		"no master":        {func(m fstest.MapFS) { delete(m, "master.m3u8") }, want360, "master.m3u8"},
		"segment missing":  {func(m fstest.MapFS) { delete(m, "v360/2.m4s") }, want360, "v360/2.m4s"},
		"segment empty":    {func(m fstest.MapFS) { m["audio/1.m4s"] = &fstest.MapFile{} }, want360, "audio/1.m4s"},
		"init missing":     {func(m fstest.MapFS) { delete(m, "v360/init.mp4") }, want360, "v360/init.mp4"},
		"playlist missing": {func(m fstest.MapFS) { delete(m, "audio/index.m3u8") }, want360, "audio/index.m3u8"},
		"no endlist":       {edit("v360/index.m3u8", func(s string) string { return strings.Replace(s, "#EXT-X-ENDLIST", "", 1) }), want360, "v360/index.m3u8"},
		"too short":        {nil, StreamWant{Renditions: want360.Renditions, HasAudio: true, VideoMS: 12_000, AudioMS: 7000}, "v360/index.m3u8"},
		"audio too short":  {nil, StreamWant{Renditions: want360.Renditions, HasAudio: true, VideoMS: 7000, AudioMS: 12_000}, "audio/index.m3u8"},
		"variant missing":  {nil, StreamWant{Renditions: []Rendition{{Name: "480", Width: 854, Height: 480}, {Name: "360", Width: 640, Height: 360}}, HasAudio: true, VideoMS: 7000, AudioMS: 7000}, "master.m3u8"},
		"wrong resolution": {nil, StreamWant{Renditions: []Rendition{{Name: "360", Width: 480, Height: 360}}, HasAudio: true, VideoMS: 7000, AudioMS: 7000}, "master.m3u8"},
		"mpd not xml":      {func(m fstest.MapFS) { m["manifest.mpd"] = &fstest.MapFile{Data: []byte("not xml")} }, want360, "manifest.mpd"},
		"mpd wrong size":   {edit("manifest.mpd", func(s string) string { return strings.Replace(s, `width="640"`, `width="600"`, 1) }), want360, "manifest.mpd"},
		"mpd segment count": {edit("manifest.mpd", func(s string) string {
			return strings.Replace(s, `<S t="76800" d="12800"/>`, `<S t="76800" d="12800" r="1"/>`, 1)
		}), want360, "manifest.mpd"},
		"no audio group": {edit("master.m3u8", func(s string) string { return strings.Replace(s, "#EXT-X-MEDIA:TYPE=AUDIO", "#X", 1) }), want360, "master.m3u8"},
	} {
		m := streamFS(t, "av")
		if c.break_ != nil {
			c.break_(m)
		}
		_, err := CheckStream(m, c.want)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Code != CodeStreamCheck || !strings.Contains(rej.Detail, c.file) {
			t.Errorf("%s: err = %v, want %s naming %s", name, err, CodeStreamCheck, c.file)
		}
	}
}

func TestCheckStream_NoAudio(t *testing.T) {
	w := want360
	w.HasAudio, w.AudioMS = false, 0
	files, err := CheckStream(streamFS(t, "video"), w)
	if err != nil || len(files) != 1 || files[0].Name != "v360" {
		t.Fatalf("CheckStream = %+v, %v", files, err)
	}
	var rej *Rejection
	if _, err := CheckStream(streamFS(t, "video"), want360); !errors.As(err, &rej) || rej.Code != CodeStreamCheck {
		t.Fatalf("audio wanted, none packaged: err = %v", err)
	}
}

var wantSubs = StreamWant{Renditions: want360.Renditions, HasAudio: true, VideoMS: 7000, AudioMS: 7000,
	Subtitles: []TextWant{{Lang: "pl", LastEndMS: 7500}, {Lang: "en", LastEndMS: 7500}}}

func TestCheckStream_Subtitles(t *testing.T) {
	files, err := CheckStream(streamFS(t, "subs"), wantSubs)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Name != "v360" || files[1].Name != "audio" {
		t.Fatalf("files = %+v, want v360 and audio only", files)
	}
}

func TestCheckStream_SubtitlesFails(t *testing.T) {
	edit := func(f string, change func(string) string) func(fstest.MapFS) {
		return func(m fstest.MapFS) { m[f] = &fstest.MapFile{Data: []byte(change(string(m[f].Data)))} }
	}
	noSubs := wantSubs
	noSubs.Subtitles = nil
	onlyPL := wantSubs
	onlyPL.Subtitles = wantSubs.Subtitles[:1]
	for name, c := range map[string]struct {
		break_ func(fstest.MapFS)
		want   StreamWant
		file   string
	}{
		"no en entry": {edit("master.m3u8", func(s string) string {
			return strings.Replace(s, `#EXT-X-MEDIA:TYPE=SUBTITLES,URI="text-en/index.m3u8"`, "#X", 1)
		}), wantSubs, "master.m3u8"},
		"no endlist":      {edit("text-pl/index.m3u8", func(s string) string { return strings.Replace(s, "#EXT-X-ENDLIST", "", 1) }), wantSubs, "text-pl/index.m3u8"},
		"segment missing": {func(m fstest.MapFS) { delete(m, "text-pl/2.vtt") }, wantSubs, "text-pl/2.vtt"},
		"segment empty":   {func(m fstest.MapFS) { m["text-pl/1.vtt"] = &fstest.MapFile{} }, wantSubs, "text-pl/1.vtt"},
		"mpd count": {edit("manifest.mpd", func(s string) string {
			return strings.Replace(s, `<S t="0" d="6000" r="1"/>`, `<S t="0" d="6000" r="2"/>`, 1)
		}), wantSubs, "manifest.mpd"},
		"ends before last cue": {edit("text-pl/index.m3u8", func(s string) string {
			return strings.Replace(s, "#EXTINF:6.000,\n2.vtt\n", "", 1)
		}), wantSubs, "text-pl/index.m3u8"},
		"not asked for":   {nil, noSubs, "master.m3u8"},
		"extra language":  {nil, onlyPL, "master.m3u8"},
	} {
		m := streamFS(t, "subs")
		if c.break_ != nil {
			c.break_(m)
		}
		_, err := CheckStream(m, c.want)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Code != CodeStreamCheck || !strings.Contains(rej.Detail, c.file) {
			t.Errorf("%s: err = %v, want %s naming %s", name, err, CodeStreamCheck, c.file)
		}
	}
}

func TestCheckStream_SubtitlesPastVideo(t *testing.T) {
	w := wantSubs
	w.Subtitles = []TextWant{{Lang: "pl", LastEndMS: 8001}, {Lang: "en", LastEndMS: 7500}}
	_, err := CheckStream(streamFS(t, "subs"), w)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Code != CodeStreamCheck || !strings.Contains(rej.Detail, "text-pl") {
		t.Fatalf("err = %v, want %s naming text-pl", err, CodeStreamCheck)
	}
}
