package domain

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Errors of title editing.
var (
	ErrVersionConflict = errors.New("catalog: title changed in the meantime")
	ErrSlugTaken       = errors.New("catalog: slug taken")
	ErrSlugLocked      = errors.New("catalog: slug locked after first publication")
	ErrImageType       = errors.New("catalog: not a JPEG or PNG image")
)

// Limits of the title form.
const (
	MaxNameRunes     = 200
	MaxSynopsisRunes = 5000
	MinYear          = 1900
	MaxDurationMin   = 600
	maxSlugLen       = 80
)

// TitleInput is what an editor submits for a title.
type TitleInput struct {
	Slug        string
	Year        int // 0 = unknown
	DurationMin int // 0 = unknown
	Texts       map[string]Translation
}

// FieldErrors maps a form field (slug, year, duration_min, name.<loc>,
// synopsis.<loc>) to an i18n message key.
type FieldErrors map[string]string

// Validate checks in against the form rules; nil means valid.
func (in TitleInput) Validate(defaultLocale string, locales []string, thisYear int) FieldErrors {
	fe := FieldErrors{}
	if !ValidSlug(in.Slug) {
		fe["slug"] = "err.slug_format"
	}
	if in.Year != 0 && (in.Year < MinYear || in.Year > thisYear+2) {
		fe["year"] = "err.year_range"
	}
	if in.DurationMin < 0 || in.DurationMin > MaxDurationMin {
		fe["duration_min"] = "err.duration_range"
	}
	if strings.TrimSpace(in.Texts[defaultLocale].Name) == "" {
		fe["name."+defaultLocale] = "err.required"
	}
	for loc, tr := range in.Texts {
		name := strings.TrimSpace(tr.Name)
		switch {
		case !slices.Contains(locales, loc):
			fe["name."+loc] = "err.unknown_locale"
			continue
		case utf8.RuneCountInString(name) > MaxNameRunes:
			fe["name."+loc] = "err.too_long"
		case name == "" && loc != defaultLocale && strings.TrimSpace(tr.Synopsis) != "":
			fe["name."+loc] = "err.name_for_synopsis"
		}
		if utf8.RuneCountInString(tr.Synopsis) > MaxSynopsisRunes {
			fe["synopsis."+loc] = "err.too_long"
		}
	}
	if len(fe) == 0 {
		return nil
	}
	return fe
}

// latin transliterates lowercase Latin letters with diacritics (Polish first, then
// other European languages) to ASCII for slugs.
var latin = strings.NewReplacer(
	"ą", "a", "à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "ā", "a", "ă", "a", "ǎ", "a",
	"ć", "c", "ç", "c", "č", "c", "ĉ", "c", "ċ", "c", "ď", "d", "đ", "d", "ę", "e", "è", "e", "é", "e",
	"ê", "e", "ë", "e", "ē", "e", "ĕ", "e", "ė", "e", "ě", "e", "ğ", "g", "ĝ", "g", "ġ", "g", "ģ", "g",
	"ĥ", "h", "ħ", "h", "ì", "i", "í", "i", "î", "i", "ï", "i", "ī", "i", "ĭ", "i", "į", "i", "ı", "i",
	"ĵ", "j", "ķ", "k", "ł", "l", "ĺ", "l", "ļ", "l", "ľ", "l", "ŀ", "l", "ń", "n", "ñ", "n", "ň", "n",
	"ņ", "n", "ó", "o", "ò", "o", "ô", "o", "õ", "o", "ö", "o", "ø", "o", "ō", "o", "ŏ", "o", "ő", "o",
	"ŕ", "r", "ř", "r", "ŗ", "r", "ś", "s", "š", "s", "ş", "s", "ŝ", "s", "ș", "s", "ť", "t", "ţ", "t",
	"ŧ", "t", "ț", "t", "ù", "u", "ú", "u", "û", "u", "ü", "u", "ū", "u", "ŭ", "u", "ů", "u", "ű", "u",
	"ų", "u", "ŵ", "w", "ý", "y", "ÿ", "y", "ŷ", "y", "ź", "z", "ż", "z", "ž", "z", "ß", "ss", "æ", "ae",
	"œ", "oe", "þ", "th", "ð", "d",
)

// SuggestSlug turns a title name into a slug: lowercase ASCII, Latin letters with
// diacritics transliterated, anything else collapsed into single dashes, at most 80 bytes.
func SuggestSlug(name string) string {
	s := latin.Replace(strings.ToLower(name))
	var b strings.Builder
	dash := false
	for _, r := range s {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		dash = true
	}
	out := b.String()
	if len(out) > maxSlugLen {
		out = strings.TrimRight(out[:maxSlugLen], "-")
	}
	return out
}

// AdminTitle is a title as the admin panel sees it: drafts included.
type AdminTitle struct {
	ID               string
	Slug             string
	Year             int
	DurationMin      int
	Published        bool
	FirstPublishedAt *time.Time
	FreeForViewers   bool // any signed-in viewer may watch (S5 PR 3a)
	Version          int
	UpdatedAt        time.Time
	Texts            map[string]Translation
	Images           []string // paths relative to the media dir, first is the poster
}

// SlugLocked reports whether the slug may no longer change (published at least once).
func (t AdminTitle) SlugLocked() bool { return t.FirstPublishedAt != nil }

// ImageExtFor returns the file extension for an uploaded image by its first
// bytes: jpg, png or webp; anything else is ErrImageType.
func ImageExtFor(head []byte) (string, error) {
	switch {
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return "jpg", nil
	case bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}):
		return "png", nil
	case len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")):
		return "webp", nil
	}
	return "", ErrImageType
}
