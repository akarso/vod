package domain_test

import (
	"testing"

	"github.com/akarso/vod/internal/catalog/domain"
)

func TestTitleText_FallsBackToDefaultLocale(t *testing.T) {
	title := domain.Title{Translations: map[string]domain.Translation{
		"pl": {Name: "Wesele", Synopsis: "Opis"},
		"en": {Name: "", Synopsis: "only synopsis"},
	}}
	if got := title.Text("en", "pl"); got.Name != "Wesele" || got.Synopsis != "Opis" {
		t.Fatalf("empty en name must fall back wholesale to pl, got %+v", got)
	}
	title.Translations["en"] = domain.Translation{Name: "The Wedding"}
	if got := title.Text("en", "pl"); got.Name != "The Wedding" || got.Synopsis != "" {
		t.Fatalf("existing en used as is, got %+v", got)
	}
	if got := (domain.Title{}).Text("en", "pl"); got != (domain.Translation{}) {
		t.Fatalf("no translations -> zero value, got %+v", got)
	}
}

func TestCollectionLabel_Fallback(t *testing.T) {
	c := domain.Collection{Slug: "dramat", Names: map[string]string{"pl": "Dramat"}}
	if got := c.Label("en", "pl"); got != "Dramat" {
		t.Fatalf("got %q", got)
	}
	if got := (domain.Collection{Slug: "x"}).Label("en", "pl"); got != "x" {
		t.Fatalf("no names -> slug, got %q", got)
	}
}

func TestFeatured_FirstWithImage(t *testing.T) {
	got, ok := domain.Featured([]domain.Title{{Slug: "a"}, {Slug: "b", Images: []string{"b.jpg"}}, {Slug: "c", Images: []string{"c.jpg"}}})
	if !ok || got.Slug != "b" {
		t.Fatalf("got %q ok=%v, want b", got.Slug, ok)
	}
}

func TestFeatured_NoImagesTakesFirst(t *testing.T) {
	got, ok := domain.Featured([]domain.Title{{Slug: "a"}, {Slug: "b"}})
	if !ok || got.Slug != "a" {
		t.Fatalf("got %q ok=%v, want a", got.Slug, ok)
	}
}

func TestFeatured_Empty(t *testing.T) {
	if _, ok := domain.Featured(nil); ok {
		t.Fatal("want ok=false for an empty catalog")
	}
}
