package theme

import "strconv"

// Sample data for theme:check, theme:fixtures and theme:preview: made-up titles, no
// real repertoire. Pictures are theme files (static/preview/title-N.jpg), so a theme
// can show its own photos in the preview by overriding them.

// previewSite is the site name on fixture pages.
const previewSite = "VOD"

type fixtureText struct{ name, synopsis string }

type fixtureTitle struct {
	slug       string
	text       map[string]fixtureText
	year, min  int
	image      int // static/preview/title-<image>.jpg
	collection string
	credits    []CreditVM
}

var fixtureCollections = []struct {
	slug  string
	names map[string]string
}{
	{"dramat", map[string]string{"pl": "Dramat", "en": "Drama"}},
	{"komedia", map[string]string{"pl": "Komedia", "en": "Comedy"}},
}

var fixtureTitles = []fixtureTitle{
	{"sample", map[string]fixtureText{
		"pl": {"Ogród o zmierzchu", "Troje rodzeństwa wraca do domu, który trzeba sprzedać do końca lata. Każde pamięta ten ogród inaczej. Kameralny dramat o tym, co zostaje, gdy dom przestaje być wspólny."},
		"en": {"The Garden at Dusk", "Three siblings return to a house that must be sold by the end of summer. Each remembers the garden differently. A chamber drama about what remains when a home stops being shared."},
	}, 2023, 105, 1, "dramat", []CreditVM{{"Anna Wiśniewska", "director"}, {"Piotr Zieliński", "actor"}, {"Maria Lewandowska", "actor"}}},
	{"list-z-lizbony", map[string]fixtureText{
		"pl": {"List z Lizbony", "Tłumaczka dostaje list sprzed czterdziestu lat, zaadresowany do jej matki. Podróż śladem nadawcy zmienia wszystko, co wiedziała o rodzinie."},
		"en": {"A Letter from Lisbon", "A translator receives a forty-year-old letter addressed to her mother. Following its sender changes everything she knew about her family."},
	}, 2022, 95, 2, "dramat", nil},
	{"noc-w-hotelu-pod-zlota-gwiazda", map[string]fixtureText{
		"pl": {"Noc w hotelu „Pod Złotą Gwiazdą”, czyli wszystko, czego nie powiedzieliśmy", "Jedna noc, jeden hotel, siedmioro gości i awaria prądu. Komedia omyłek, w której nikt nie jest tym, za kogo się podaje."},
		"en": {"A Night at the Golden Star Hotel, or Everything We Never Said", "One night, one hotel, seven guests and a power cut. A comedy of errors in which nobody is who they claim to be."},
	}, 2021, 120, 3, "komedia", nil},
	{"krzeslo", map[string]fixtureText{
		"pl": {"Krzesło", "Monodram o człowieku, który przez trzydzieści lat pilnował jednego krzesła w muzeum. Zabawny i przejmujący."},
		"en": {"The Chair", "A one-man show about a man who guarded a single museum chair for thirty years. Funny and moving."},
	}, 2020, 70, 4, "komedia", nil},
	{"zimowa-podroz", map[string]fixtureText{
		"pl": {"Zimowa podróż", "Pianista traci słuch na tydzień przed najważniejszym koncertem. Spektakl z muzyką na żywo."},
		"en": {"Winter Journey", "A pianist loses his hearing a week before the most important concert of his life. With live music."},
	}, 2019, 110, 5, "dramat", nil},
	{"wesele-po-latach", map[string]fixtureText{
		"pl": {"Wesele po latach", "Dwadzieścia lat po ślubie para urządza drugie wesele. Goście przychodzą z dawnymi urazami."},
		"en": {"The Wedding, Years Later", "Twenty years on, a couple throws a second wedding. The guests bring old grudges."},
	}, 2018, 100, 6, "komedia", nil},
}

func fixtureImage(n int) string { return "/static/preview/title-" + strconv.Itoa(n) + ".jpg" }

func (ft fixtureTitle) textIn(locale string) fixtureText {
	if t, ok := ft.text[locale]; ok {
		return t
	}
	return ft.text["pl"]
}

func (e *Engine) fixtureCard(locale string, ft fixtureTitle) Card {
	p, _ := e.Path(locale, "title", ft.slug)
	t := ft.textIn(locale)
	return Card{Name: t.name, URL: p, Poster: fixtureImage(ft.image), Teaser: t.synopsis, Year: ft.year, DurationMin: ft.min}
}

// fixtureCards are all sample titles as cards.
func (e *Engine) fixtureCards(locale string) []Card {
	out := make([]Card, 0, len(fixtureTitles))
	for _, ft := range fixtureTitles {
		out = append(out, e.fixtureCard(locale, ft))
	}
	return out
}

func (e *Engine) fixtureCollectionLinks(locale string) []CollectionLink {
	var out []CollectionLink
	for _, c := range fixtureCollections {
		p, _ := e.Path(locale, "collection", c.slug)
		out = append(out, CollectionLink{Name: c.names[locale], URL: p})
	}
	return out
}

func (e *Engine) fixtureHome(locale, site string) HomeVM {
	vm := e.HomeVM(locale, site)
	f := e.fixtureCard(locale, fixtureTitles[0])
	vm.Featured = &f
	for _, c := range fixtureCollections {
		p, _ := e.Path(locale, "collection", c.slug)
		row := HomeRow{Heading: c.names[locale], URL: p}
		for _, ft := range fixtureTitles {
			if ft.collection == c.slug {
				row.Titles = append(row.Titles, e.fixtureCard(locale, ft))
			}
		}
		vm.Rows = append(vm.Rows, row)
	}
	return vm
}

func (e *Engine) fixtureTitle(locale, site string, ft fixtureTitle) (TitleVM, error) {
	t := ft.textIn(locale)
	b, err := e.Base(locale, site, PageMeta{Title: t.name, Description: t.synopsis, OGType: "video.movie", Route: "title", Args: []string{ft.slug}})
	if err != nil {
		return TitleVM{}, err
	}
	cp, _ := e.Path(locale, "catalog")
	vm := TitleVM{Base: b, Name: t.name, Synopsis: t.synopsis, Year: ft.year, DurationMin: ft.min, CatalogURL: cp}
	for _, c := range ft.credits {
		if label, ok := e.T(locale, "role."+c.Role); ok {
			c.Role = label // as the catalog does: a known role key is shown translated
		}
		vm.Credits = append(vm.Credits, c)
	}
	for i := range 3 {
		alt := t.name
		if i > 0 {
			alt += " (" + strconv.Itoa(i+1) + ")"
		}
		vm.Images = append(vm.Images, Image{URL: fixtureImage((ft.image+i-1)%len(fixtureTitles) + 1), Alt: alt})
	}
	for _, c := range e.fixtureCollectionLinks(locale) {
		if p, _ := e.Path(locale, "collection", ft.collection); p == c.URL {
			vm.Collections = append(vm.Collections, c)
		}
	}
	return vm, nil
}

// fixtureCollection is the catalog page of one sample collection.
func (e *Engine) fixtureCollection(locale, site, slug string) (CatalogVM, error) {
	var name string
	for _, c := range fixtureCollections {
		if c.slug == slug {
			name = c.names[locale]
		}
	}
	b, err := e.Base(locale, site, PageMeta{Title: name, Route: "collection", Args: []string{slug}})
	if err != nil {
		return CatalogVM{}, err
	}
	vm := CatalogVM{Base: b, Heading: name}
	vm.AllURL, _ = e.Path(locale, "catalog")
	vm.Collections = e.fixtureCollectionLinks(locale)
	for i := range vm.Collections {
		p, _ := e.Path(locale, "collection", slug)
		vm.Collections[i].Active = vm.Collections[i].URL == p
	}
	for _, ft := range fixtureTitles {
		if ft.collection == slug {
			vm.Titles = append(vm.Titles, e.fixtureCard(locale, ft))
		}
	}
	return vm, nil
}
