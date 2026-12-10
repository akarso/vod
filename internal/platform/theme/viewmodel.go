package theme

// The types in this file are the theme contract (version ContractVersion):
// templates receive these view-models, never domain entities.

// LocaleLink points to the same page in another locale.
type LocaleLink struct {
	Locale string
	Name   string
	URL    string
}

// Base is embedded in every page view-model; the layout reads these fields.
type Base struct {
	SiteName   string
	Locale     string
	Title      string
	AltLocales []LocaleLink
}

// HomeVM is the view-model of pages/home.html.
type HomeVM struct {
	Base
}

// ContractPages lists the pages every theme must be able to render.
var ContractPages = []string{"home"}

// requiredFiles must exist in the (overlaid) theme.
var requiredFiles = []string{"theme.yaml", "layouts/base.html", "pages/home.html"}
