package domain

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxSubtitleBytes is the largest subtitle file accepted (a 2 h show is
// about 100-200 KB).
const MaxSubtitleBytes = 1 << 20

// Subtitle file errors; the panel shows titles.subtitles_error.<code>.
const (
	SubTooLarge  = "too_large"
	SubEncoding  = "encoding"
	SubHeader    = "header"
	SubTiming    = "timing"
	SubOrder     = "order"
	SubEmptyText = "empty_text"
	SubNoCues    = "no_cues"
	SubTooLong   = "too_long"
)

// SubtitleError is a refused subtitle file. Line is 1-based; 0 means the
// whole file.
type SubtitleError struct {
	Code string
	Line int
}

func (e *SubtitleError) Error() string {
	if e.Line == 0 {
		return "subtitles: " + e.Code
	}
	return fmt.Sprintf("subtitles: line %d: %s", e.Line, e.Code)
}

// ParsedSubtitles is an accepted file, normalised to WebVTT (UTF-8, LF).
// LastLine is the timing line of the cue that ends last.
type ParsedSubtitles struct {
	Body      string
	Cues      int
	LastEndMS int64
	LastLine  int
}

// Subtitle is one language's subtitles, as packaging needs them.
type Subtitle struct {
	Lang      string
	Body      string
	LastEndMS int64
}

// SubtitleInfo describes stored subtitles for the panel.
type SubtitleInfo struct {
	Lang      string
	Cues      int
	UpdatedAt time.Time
	// CopiedFrom is the recording they were copied from (the copy button,
	// a reencode); "" when uploaded for this one.
	CopiedFrom string
	// Behind: a later change there did not fit this recording's length,
	// so this copy is older than the source.
	Behind bool
}

// subtitleSlackMS: how far the last cue may run past the recording.
const subtitleSlackMS = 1000

// Fits checks the last cue against the recording's length; an unknown
// length (0) fits.
func (p ParsedSubtitles) Fits(durationMS int64) error {
	if durationMS > 0 && p.LastEndMS > durationMS+subtitleSlackMS {
		return &SubtitleError{Code: SubTooLong, Line: p.LastLine}
	}
	return nil
}

// subtitleNames lists the languages subtitles may be in: each needs its
// own name for players and an ISO 639-2 code (LangCode) for the packager.
var subtitleNames = map[string]string{"pl": "Polski", "en": "English"}

// SubtitleLangKnown reports whether subtitles can be packaged in lang.
func SubtitleLangKnown(lang string) bool {
	_, ok := subtitleNames[lang]
	return ok
}

// SubtitleName is a language's own name, as players list the track.
func SubtitleName(lang string) string {
	if n, ok := subtitleNames[lang]; ok {
		return n
	}
	return lang
}

// LangCode maps a site locale to its ISO 639-2 code.
func LangCode(locale string) string {
	if locale == "en" {
		return "eng"
	}
	return "pol"
}

type subLine struct {
	n int
	s string
}

// ParseSubtitles checks a WebVTT or SRT file and returns it as WebVTT. A
// refused file is a *SubtitleError.
func ParseSubtitles(data []byte) (ParsedSubtitles, error) {
	if len(data) > MaxSubtitleBytes {
		return ParsedSubtitles{}, &SubtitleError{Code: SubTooLarge}
	}
	s := strings.TrimPrefix(string(data), "\ufeff")
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	raw := strings.Split(s, "\n")
	for i, l := range raw {
		if !utf8.ValidString(l) {
			return ParsedSubtitles{}, &SubtitleError{Code: SubEncoding, Line: i + 1}
		}
	}
	blocks := splitBlocks(raw)
	if len(blocks) == 0 {
		return ParsedSubtitles{}, &SubtitleError{Code: SubHeader, Line: 1}
	}
	head := blocks[0][0]
	switch {
	case head.s == "WEBVTT" || strings.HasPrefix(head.s, "WEBVTT ") || strings.HasPrefix(head.s, "WEBVTT\t"):
		return parseVTT(blocks)
	case len(blocks[0]) > 1 && isInt(head.s) && strings.Contains(blocks[0][1].s, "-->"):
		return parseSRT(blocks)
	}
	return ParsedSubtitles{}, &SubtitleError{Code: SubHeader, Line: head.n}
}

func splitBlocks(raw []string) [][]subLine {
	var out [][]subLine
	var cur []subLine
	for i, l := range raw {
		if strings.TrimSpace(l) == "" {
			if cur != nil {
				out = append(out, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, subLine{i + 1, strings.TrimRight(l, " \t")})
	}
	if cur != nil {
		out = append(out, cur)
	}
	return out
}

type cueSink struct {
	p   ParsedSubtitles
	out []string
}

// cue checks one cue (timing line and text) and adds it.
func (c *cueSink) cue(timing subLine, text []subLine, sep byte, id string) error {
	start, end, ok := parseTiming(timing.s, sep)
	switch {
	case !ok:
		return &SubtitleError{Code: SubTiming, Line: timing.n}
	case end <= start:
		return &SubtitleError{Code: SubOrder, Line: timing.n}
	case len(text) == 0:
		return &SubtitleError{Code: SubEmptyText, Line: timing.n}
	}
	c.p.Cues++
	if end > c.p.LastEndMS {
		c.p.LastEndMS, c.p.LastLine = end, timing.n
	}
	lines := []string{}
	if id != "" {
		lines = append(lines, id)
	}
	t := timing.s
	if sep == ',' {
		t = strings.ReplaceAll(t, ",", ".")
	}
	lines = append(lines, t)
	for _, l := range text {
		lines = append(lines, l.s)
	}
	c.out = append(c.out, strings.Join(lines, "\n"))
	return nil
}

func (c *cueSink) done() (ParsedSubtitles, error) {
	if c.p.Cues == 0 {
		return ParsedSubtitles{}, &SubtitleError{Code: SubNoCues}
	}
	c.p.Body = strings.Join(c.out, "\n\n") + "\n"
	return c.p, nil
}

func parseVTT(blocks [][]subLine) (ParsedSubtitles, error) {
	c := &cueSink{}
	var head []string
	for _, l := range blocks[0] {
		head = append(head, l.s)
	}
	c.out = append(c.out, strings.Join(head, "\n"))
	for _, b := range blocks[1:] {
		first := b[0].s
		if strings.HasPrefix(first, "NOTE") || first == "STYLE" || first == "REGION" {
			var keep []string
			for _, l := range b {
				keep = append(keep, l.s)
			}
			c.out = append(c.out, strings.Join(keep, "\n"))
			continue
		}
		id, rest := "", b
		if !strings.Contains(first, "-->") && len(b) > 1 && strings.Contains(b[1].s, "-->") {
			id, rest = first, b[1:]
		}
		if err := c.cue(rest[0], rest[1:], '.', id); err != nil {
			return ParsedSubtitles{}, err
		}
	}
	return c.done()
}

func parseSRT(blocks [][]subLine) (ParsedSubtitles, error) {
	c := &cueSink{out: []string{"WEBVTT"}}
	for _, b := range blocks {
		rest := b
		if isInt(b[0].s) && len(b) > 1 {
			rest = b[1:]
		}
		if err := c.cue(rest[0], rest[1:], ',', ""); err != nil {
			return ParsedSubtitles{}, err
		}
	}
	return c.done()
}

func isInt(s string) bool {
	_, err := strconv.Atoi(strings.TrimSpace(s))
	return err == nil
}

// parseTiming reads "start --> end [settings]"; sep separates the
// milliseconds ('.' in WebVTT, ',' in SRT).
func parseTiming(line string, sep byte) (start, end int64, ok bool) {
	a, b, found := strings.Cut(line, "-->")
	if !found {
		return 0, 0, false
	}
	fields := strings.Fields(b)
	if len(fields) == 0 {
		return 0, 0, false
	}
	start, ok1 := parseStamp(strings.TrimSpace(a), sep)
	end, ok2 := parseStamp(fields[0], sep)
	return start, end, ok1 && ok2
}

// parseStamp reads (hh:)mm:ss<sep>mmm.
func parseStamp(s string, sep byte) (int64, bool) {
	i := strings.LastIndexByte(s, sep)
	if i < 0 || len(s)-i-1 != 3 {
		return 0, false
	}
	ms, ok := digits(s[i+1:])
	if !ok {
		return 0, false
	}
	parts := strings.Split(s[:i], ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var v [3]int64
	for k, p := range parts {
		if len(p) < 2 && (k != 0 || len(parts) != 3) { // only a leading hour may have one digit
			return 0, false
		}
		n, ok := digits(p)
		if !ok {
			return 0, false
		}
		v[3-len(parts)+k] = n
	}
	if v[1] > 59 || v[2] > 59 {
		return 0, false
	}
	return ((v[0]*60+v[1])*60+v[2])*1000 + ms, true
}

func digits(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int64(r-'0')
	}
	return n, true
}
