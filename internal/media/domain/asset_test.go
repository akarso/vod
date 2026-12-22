package domain_test

import (
	"errors"
	"testing"

	"github.com/akarso/vod/internal/media/domain"
)

const gb = int64(1) << 30

var limits = domain.Limits{MaxBytes: 200 * gb, ReserveBytes: 20 * gb}

func TestCheckUpload(t *testing.T) {
	cases := []struct {
		name       string
		file       string
		size, free int64
		ext        string
		err        error
	}{
		{"mov upper case", "Wesele.MOV", 1 * gb, 100 * gb, "mov", nil},
		{"all types", "a.mkv", gb, 100 * gb, "mkv", nil},
		{"exe", "a.exe", gb, 100 * gb, "", domain.ErrFileType},
		{"no extension", "bez-rozszerzenia", gb, 100 * gb, "", domain.ErrFileType},
		{"dot only", "plik.", gb, 100 * gb, "", domain.ErrFileType},
		{"over max", "a.mp4", 201 * gb, 1000 * gb, "", domain.ErrTooLarge},
		{"exactly max", "a.mp4", 200 * gb, 1000 * gb, "mp4", nil},
		{"zero", "a.mp4", 0, 100 * gb, "", domain.ErrTooLarge},
		{"no room for reserve", "a.mp4", 81 * gb, 100 * gb, "", domain.ErrNoSpace},
		{"fits with reserve", "a.mp4", 80 * gb, 100 * gb, "mp4", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext, err := domain.CheckUpload(c.file, c.size, c.free, limits)
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) || ext != c.ext {
				t.Fatalf("CheckUpload = %q, %v; want %q, %v", ext, err, c.ext, c.err)
			}
		})
	}
	for _, f := range []string{"a.mp4", "a.mov", "a.mkv", "a.mxf", "a.m4v", "a.webm", "a.avi"} {
		if _, err := domain.CheckUpload(f, gb, 100*gb, limits); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestOriginalKey(t *testing.T) {
	if got := domain.OriginalKey("abc123", "mov"); got != "originals/abc123.mov" {
		t.Fatalf("OriginalKey = %q", got)
	}
}

func TestVideoExtensions(t *testing.T) {
	got := domain.VideoExtensions()
	want := []string{"avi", "m4v", "mkv", "mov", "mp4", "mxf", "webm"}
	if len(got) != len(want) {
		t.Fatalf("VideoExtensions = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("VideoExtensions = %v, want %v", got, want)
		}
	}
}
