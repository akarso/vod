package domain

import (
	"errors"
	"strings"
	"testing"
)

func subErr(t *testing.T, err error) *SubtitleError {
	t.Helper()
	var se *SubtitleError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want *SubtitleError", err)
	}
	return se
}

func TestParseSubtitles_WebVTT(t *testing.T) {
	in := "WEBVTT\n\n00:00:01.000 --> 00:00:03.000 align:center\nZażółć\n\nNOTE x\n\n01:02.500 --> 01:04.000\nDruga\n"
	p, err := ParseSubtitles([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if p.Cues != 2 || p.LastEndMS != 64000 {
		t.Errorf("cues %d, last end %d; want 2, 64000", p.Cues, p.LastEndMS)
	}
	if !strings.HasPrefix(p.Body, "WEBVTT\n") || !strings.Contains(p.Body, "align:center") || !strings.Contains(p.Body, "NOTE x") {
		t.Errorf("body = %q", p.Body)
	}
	if p.LastLine != 8 {
		t.Errorf("last line %d, want 8", p.LastLine)
	}
}

func TestParseSubtitles_SRTWithBOMAndCRLF(t *testing.T) {
	in := "\ufeff1\r\n00:00:01,000 --> 00:00:03,000\r\nRaz\r\n\r\n2\r\n00:00:04,000 --> 00:00:05,500\r\nDwa\r\n"
	p, err := ParseSubtitles([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nRaz\n\n00:00:04.000 --> 00:00:05.500\nDwa\n"
	if p.Body != want {
		t.Errorf("body = %q\nwant  %q", p.Body, want)
	}
	if p.Cues != 2 || p.LastEndMS != 5500 {
		t.Errorf("cues %d, last end %d", p.Cues, p.LastEndMS)
	}
}

func TestParseSubtitles_NotUTF8(t *testing.T) {
	_, err := ParseSubtitles([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n\xb3\xf3d\xbc\n"))
	if se := subErr(t, err); se.Code != SubEncoding || se.Line != 4 {
		t.Errorf("got %+v, want encoding at line 4", se)
	}
}

func TestParseSubtitles_Errors(t *testing.T) {
	cases := []struct {
		name, in string
		code     string
		line     int
	}{
		{"no header", "Hello\n\n00:00:01.000 --> 00:00:02.000\nx\n", SubHeader, 1},
		{"bad timing", "WEBVTT\n\n00:00:0x.000 --> 00:00:02.000\nx\n", SubTiming, 3},
		{"bad srt timing", "1\n00:00:01,000 --> 00:00:02,000\nx\n\n2\n00:00:0x,000 --> 00:00:04,000\ny\n", SubTiming, 6},
		{"end before start", "WEBVTT\n\n00:00:03.000 --> 00:00:02.000\nx\n", SubOrder, 3},
		{"empty text", "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n\n00:00:03.000 --> 00:00:04.000\ny\n", SubEmptyText, 3},
		{"header only", "WEBVTT\n", SubNoCues, 0},
		{"too large", "WEBVTT\n\n" + strings.Repeat("x", MaxSubtitleBytes), SubTooLarge, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseSubtitles([]byte(c.in))
			if se := subErr(t, err); se.Code != c.code || se.Line != c.line {
				t.Errorf("got %+v, want %s at line %d", se, c.code, c.line)
			}
		})
	}
}

func TestParsedSubtitles_Fits(t *testing.T) {
	p := ParsedSubtitles{LastEndMS: 61000, LastLine: 7}
	if err := p.Fits(60000); err != nil {
		t.Errorf("61 s in 60 s: %v", err)
	}
	if err := p.Fits(0); err != nil {
		t.Errorf("unknown length: %v", err)
	}
	p.LastEndMS = 61001
	if se := subErr(t, p.Fits(60000)); se.Code != SubTooLong || se.Line != 7 {
		t.Errorf("got %+v", se)
	}
}

func TestSubtitleName(t *testing.T) {
	for in, want := range map[string]string{"pl": "Polski", "en": "English", "de": "de"} {
		if got := SubtitleName(in); got != want {
			t.Errorf("SubtitleName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLangCode(t *testing.T) {
	for in, want := range map[string]string{"pl": "pol", "en": "eng", "": "pol"} {
		if got := LangCode(in); got != want {
			t.Errorf("LangCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSubtitleLangKnown(t *testing.T) {
	for lang, want := range map[string]bool{"pl": true, "en": true, "uk": false, "": false} {
		if got := SubtitleLangKnown(lang); got != want {
			t.Errorf("SubtitleLangKnown(%q) = %v", lang, got)
		}
	}
}

// deploy/nginx/vod.conf redirects bodies over 4m with sub_err=too_large:
// renaming the code breaks that message.
func TestSubTooLargeMatchesNginx(t *testing.T) {
	if SubTooLarge != "too_large" {
		t.Errorf("SubTooLarge = %q; update deploy/nginx/vod.conf", SubTooLarge)
	}
}
