package main

import (
	"testing"

	catalogdomain "github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/config"
)

// The theme keeps its own copy of the slug rule (platform does not import
// catalog); it must agree with the catalog's.
func TestWatchSlugMatchesCatalog(t *testing.T) {
	e, _, err := loadEngine(config.Config{DefaultLocale: "pl"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"wesele", "a", "a-1", "1-2-3", "x9", "", "-a", "a-", "a--b", "A", "Wesele", "we_sele", "we.sele", "żółw", "a b", "a/b"} {
		_, _, ok := e.MatchWatch("/catalog/" + s + "/watch")
		if ok != catalogdomain.ValidSlug(s) {
			t.Errorf("%q: theme %v, catalog %v", s, ok, catalogdomain.ValidSlug(s))
		}
	}
}
