package domain_test

import (
	"testing"

	"github.com/akarso/vod/internal/catalog/domain"
)

func TestValidSlug(t *testing.T) {
	for s, want := range map[string]bool{"wesele": true, "a-b-1": true, "": false, "A": false, "a--b": false, "-a": false, "a/b": false, "%77": false} {
		if got := domain.ValidSlug(s); got != want {
			t.Errorf("ValidSlug(%q) = %v", s, got)
		}
	}
}

func TestImageExt(t *testing.T) {
	for s, want := range map[string]bool{"a.jpg": true, "a.JPEG": true, "x/y.avif": true, "a.html": false, "a.svg": false, "a": false, ".png": true} {
		if got := domain.ImageExt(s); got != want {
			t.Errorf("ImageExt(%q) = %v", s, got)
		}
	}
}
