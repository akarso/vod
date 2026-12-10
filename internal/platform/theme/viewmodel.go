package theme

// The types in this file are the theme contract (version ContractVersion):
// templates receive these view-models, never domain entities.

// LocaleLink points to the same page in another locale.
type LocaleLink struct {
	Locale string
	Name   string
	URL    string // path, for navigation
	AbsURL string // absolute, for hreflang
}

// Base is embedded in every page view-model; the layout reads these fields.
type Base struct {
	SiteName    string
	Locale      string
	Title       string
	Description string       // meta description; empty = omitted
	Canonical   string       // absolute URL of this page
	OGType      string       // "website" or "video.movie" etc.
	OGImage     string       // absolute URL; empty = omitted
	XDefault    string       // absolute URL for hreflang x-default
	AltLocales  []LocaleLink // language switcher: the same page in the other locales
	Hreflang    []LocaleLink // <link rel=alternate hreflang>: only locales with real content, including this one
}

// HomeVM is the view-model of pages/home.html.
type HomeVM struct {
	Base
}

// Card is a title in a list.
type Card struct {
	Name        string
	URL         string
	Poster      string // URL or ""
	Year        int    // 0 = unknown
	DurationMin int    // 0 = unknown
}

// CollectionLink is an entry of the collection filter.
type CollectionLink struct {
	Name   string
	URL    string
	Active bool
}

// CatalogVM is the view-model of pages/catalog.html (all titles, or one collection).
type CatalogVM struct {
	Base
	Heading     string
	Titles      []Card
	Collections []CollectionLink
	AllURL      string // link to the unfiltered list
	AllActive   bool
}

// Image is a title picture.
type Image struct {
	URL string
	Alt string
}

// CreditVM is a contributor with a (translated) role.
type CreditVM struct {
	Name string
	Role string
}

// TitleVM is the view-model of pages/title.html.
type TitleVM struct {
	Base
	Name        string
	Synopsis    string
	Year        int
	DurationMin int
	Images      []Image
	Credits     []CreditVM
	Collections []CollectionLink
	CatalogURL  string
}

// NotFoundVM is the view-model of pages/notfound.html.
type NotFoundVM struct {
	Base
}

// ContractPages lists the pages every theme must be able to render.
var ContractPages = []string{"home", "catalog", "title", "notfound"}

// requiredFiles must exist in the (overlaid) theme.
var requiredFiles = []string{"theme.yaml", "layouts/base.html", "pages/home.html", "pages/catalog.html", "pages/title.html", "pages/notfound.html"}
