package domain_test

import (
	"testing"

	"github.com/akarso/vod/internal/playback/domain"
)

func TestNewSessionID(t *testing.T) {
	a, b := domain.NewSessionID(), domain.NewSessionID()
	if len(a) != 22 || !domain.ValidSessionID(a) || a == b {
		t.Fatalf("ids %q %q", a, b)
	}
	for _, bad := range []string{"", "AAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAA+", "AAAAAAAAAAAAAAAAAAAAA/", "AAAAAAAAAAAAAAAAAAAA A"} {
		if domain.ValidSessionID(bad) {
			t.Errorf("ValidSessionID(%q) = true", bad)
		}
	}
}
