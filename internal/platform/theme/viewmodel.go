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
	Accounts    bool         // viewer accounts are enabled: the header shows the account link
	AltLocales  []LocaleLink // language switcher: the same page in the other locales
	Hreflang    []LocaleLink // <link rel=alternate hreflang>: only locales with real content, including this one
}

// HomeVM is the view-model of pages/home.html. Featured and Rows are empty when the
// catalog is (or, in a theme served without a database, appear to be) empty.
type HomeVM struct {
	Base
	Featured *Card // title for the hero; nil = none
	Rows     []HomeRow
}

// HomeRow is a row of titles on the home page.
type HomeRow struct {
	Heading string
	URL     string // the collection page, or the catalog for the all-titles row
	Titles  []Card
}

// Card is a title in a list.
type Card struct {
	Name        string
	URL         string
	Poster      string // URL or ""
	Teaser      string // the synopsis in the page language (themes shorten it); "" = none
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

// LoginVM is the view-model of pages/login.html. Mode selects what the page shows:
// "form" (ask for the e-mail), "sent" (check your mailbox) or "confirm" (press to sign in).
type LoginVM struct {
	Base
	Mode      string
	Email     string // form: the address typed before an error
	Error     string // form: translated error message, may be empty
	Action    string // form/confirm: URL to POST to
	Token     string // confirm: the one-time token to send back
	LoginName string // the page is "viewer" login; reserved for themes
	Next      string // form: where to return after sign-in (a player page); the theme sends it back as a hidden "next" field
}

// AccountVM is the view-model of pages/account.html (the viewer's account skeleton).
type AccountVM struct {
	Base
	Email     string
	LogoutURL string
}

// EmailVM is the view-model of emails/login_link.{html,txt}.
type EmailVM struct {
	SiteName       string
	Locale         string
	Link           string
	ExpiresMinutes int
}

// ContractPages lists the pages every theme must be able to render.
var ContractPages = []string{"home", "catalog", "title", "notfound", "login", "account"}

// ContractEmails lists the e-mails every theme must provide (emails/<name>.html and .txt,
// subject in the locale key email.<name>.subject).
var ContractEmails = []string{"login_link"}

// requiredFiles must exist in the (overlaid) theme.
var requiredFiles = []string{"theme.yaml", "layouts/base.html", "pages/home.html", "pages/catalog.html", "pages/title.html", "pages/notfound.html", "pages/login.html", "pages/account.html", "emails/login_link.html", "emails/login_link.txt"}
