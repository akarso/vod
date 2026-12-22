package domain_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/catalog/domain"
)

var locales = []string{"pl", "en"}

const thisYear = 2026

func validInput() domain.TitleInput {
	return domain.TitleInput{
		Slug: "wesele", Year: 2019, DurationMin: 120,
		Texts: map[string]domain.Translation{"pl": {Name: "Wesele", Synopsis: "Dramat."}},
	}
}

func TestValidate_OK(t *testing.T) {
	if fe := validInput().Validate("pl", locales, thisYear); fe != nil {
		t.Fatalf("Validate = %v, want nil", fe)
	}
}

func TestValidate_DefaultNameRequired(t *testing.T) {
	in := validInput()
	in.Texts = map[string]domain.Translation{"en": {Name: "Wedding"}}
	fe := in.Validate("pl", locales, thisYear)
	if !reflect.DeepEqual(fe, domain.FieldErrors{"name.pl": "err.required"}) {
		t.Fatalf("Validate = %v", fe)
	}
}

func TestValidate_Bounds(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*domain.TitleInput)
		field string // "" = valid
		key   string
	}{
		{"year 1899", func(in *domain.TitleInput) { in.Year = 1899 }, "year", "err.year_range"},
		{"year +3", func(in *domain.TitleInput) { in.Year = thisYear + 3 }, "year", "err.year_range"},
		{"year 1900", func(in *domain.TitleInput) { in.Year = 1900 }, "", ""},
		{"year +2", func(in *domain.TitleInput) { in.Year = thisYear + 2 }, "", ""},
		{"year 0", func(in *domain.TitleInput) { in.Year = 0 }, "", ""},
		{"duration 601", func(in *domain.TitleInput) { in.DurationMin = 601 }, "duration_min", "err.duration_range"},
		{"duration -1", func(in *domain.TitleInput) { in.DurationMin = -1 }, "duration_min", "err.duration_range"},
		{"duration 600", func(in *domain.TitleInput) { in.DurationMin = 600 }, "", ""},
		{"duration 0", func(in *domain.TitleInput) { in.DurationMin = 0 }, "", ""},
		{"name 201 runes", func(in *domain.TitleInput) {
			in.Texts["pl"] = domain.Translation{Name: strings.Repeat("ż", 201)}
		}, "name.pl", "err.too_long"},
		{"name 200 runes", func(in *domain.TitleInput) {
			in.Texts["pl"] = domain.Translation{Name: strings.Repeat("ż", 200)}
		}, "", ""},
		{"synopsis 5001", func(in *domain.TitleInput) {
			in.Texts["pl"] = domain.Translation{Name: "W", Synopsis: strings.Repeat("ą", 5001)}
		}, "synopsis.pl", "err.too_long"},
		{"name blank", func(in *domain.TitleInput) {
			in.Texts["pl"] = domain.Translation{Name: "   "}
		}, "name.pl", "err.required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := validInput()
			c.edit(&in)
			fe := in.Validate("pl", locales, thisYear)
			if c.field == "" {
				if fe != nil {
					t.Fatalf("Validate = %v, want nil", fe)
				}
				return
			}
			if fe[c.field] != c.key {
				t.Fatalf("Validate = %v, want %s=%s", fe, c.field, c.key)
			}
		})
	}
}

func TestValidate_SynopsisWithoutName(t *testing.T) {
	in := validInput()
	in.Texts["en"] = domain.Translation{Synopsis: "x"}
	fe := in.Validate("pl", locales, thisYear)
	if !reflect.DeepEqual(fe, domain.FieldErrors{"name.en": "err.name_for_synopsis"}) {
		t.Fatalf("Validate = %v", fe)
	}
}

func TestValidate_DefaultSynopsisWithoutNameSaysRequired(t *testing.T) {
	in := validInput()
	in.Texts["pl"] = domain.Translation{Synopsis: "x"}
	if fe := in.Validate("pl", locales, thisYear); fe["name.pl"] != "err.required" {
		t.Fatalf("Validate = %v", fe)
	}
}

func TestValidate_UnknownLocale(t *testing.T) {
	in := validInput()
	in.Texts["de"] = domain.Translation{Name: "Hochzeit"}
	fe := in.Validate("pl", locales, thisYear)
	if fe["name.de"] != "err.unknown_locale" {
		t.Fatalf("Validate = %v", fe)
	}
}

func TestValidate_SlugFormat(t *testing.T) {
	for _, s := range []string{"Wesele", "a--b", ""} {
		in := validInput()
		in.Slug = s
		if fe := in.Validate("pl", locales, thisYear); fe["slug"] != "err.slug_format" {
			t.Errorf("slug %q: Validate = %v", s, fe)
		}
	}
}

func TestSuggestSlug(t *testing.T) {
	cases := map[string]string{
		"Noc w hotelu „Pod Złotą Gwiazdą”": "noc-w-hotelu-pod-zlota-gwiazda",
		"  Łódź!! ":               "lodz",
		"":                        "",
		"ĄĆĘŁŃÓŚŹŻ ąćęłńóśźż":     "acelnoszz-acelnoszz",
		"Café Müller":             "cafe-muller",
		"Dvořák · Straße · Œuvre": "dvorak-strasse-oeuvre",
	}
	for in, want := range cases {
		if got := domain.SuggestSlug(in); got != want {
			t.Errorf("SuggestSlug(%q) = %q, want %q", in, got, want)
		}
	}
	long := domain.SuggestSlug(strings.Repeat("abcdefghi ", 12))
	if len(long) > 80 || strings.HasSuffix(long, "-") || !domain.ValidSlug(long) {
		t.Errorf("long slug = %q (%d)", long, len(long))
	}
}

func TestImageExtFor(t *testing.T) {
	cases := []struct {
		head []byte
		ext  string
	}{
		{[]byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0}, "jpg"},
		{[]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0}, "png"},
		{[]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), "webp"},
	}
	for _, c := range cases {
		got, err := domain.ImageExtFor(c.head)
		if err != nil || got != c.ext {
			t.Errorf("ImageExtFor(%x) = %q, %v; want %q", c.head, got, err, c.ext)
		}
	}
	for _, bad := range [][]byte{[]byte("<html><body>"), []byte("GIF89a....."), []byte("RIFF\x10\x00\x00\x00WAVE"), nil} {
		if _, err := domain.ImageExtFor(bad); !errors.Is(err, domain.ErrImageType) {
			t.Errorf("ImageExtFor(%q) err = %v, want ErrImageType", bad, err)
		}
	}
}

func TestAdminTitle_SlugLocked(t *testing.T) {
	if (domain.AdminTitle{}).SlugLocked() {
		t.Error("never published: locked")
	}
	now := time.Now()
	if !(domain.AdminTitle{FirstPublishedAt: &now}).SlugLocked() {
		t.Error("published once: not locked")
	}
}
