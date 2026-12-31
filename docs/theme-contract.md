# Kontrakt motywu — wersja 1

Motyw to katalog (`VOD_THEME_DIR`) nałożony plik po pliku na motyw `default` z binarki. Brakujący plik → bierze się z `default`.

## Pliki

```text
theme.yaml          name, version, contract: 1, locales: [pl, en]  (wymagany, kompletny)
layouts/base.html   wymagany; definiuje blok "content"
pages/home.html     wymagany; {{ define "content" }}…{{ end }}
pages/catalog.html  wymagany (lista tytułów i kolekcja), pages/title.html, pages/notfound.html
partials/*.html     dostępne przez {{ template "partials/<plik>.html" . }}
locales/<kod>.yaml  klucze nadpisują/uzupełniają bazowe (zagnieżdżone klucze → "a.b")
static/             serwowane pod /static/
```

## View-modele

Wszystkie strony dostają `Base`: `SiteName`, `Locale`, `Title`, `Description`, `Canonical` (absolutny), `OGType`, `OGImage` (absolutny, może być pusty), `XDefault`, `AltLocales[]{Locale, Name, URL, AbsURL}`. Layout używa ich do `<title>`, canonical, hreflang (z `x-default`) i Open Graph.

- `home` — `HomeVM`: `Featured` (karta wyróżnionego tytułu, `nil` gdy katalog pusty), `Rows[]{Heading, URL, Titles[]}` (rząd na kolekcję, do 6 tytułów; bez kolekcji jeden rząd wszystkich tytułów, `URL` = katalog). Oba puste: motyw pokazuje stronę bez tytułów (np. w `theme:preview` bez fixture'ów lub przy pustym katalogu). Wyróżniony: pierwszy tytuł katalogu ze zdjęciem, inaczej pierwszy.
- `catalog` — `CatalogVM`: `Heading`, `Titles[]{Name, URL, Poster, Teaser, Year, DurationMin}` (`Poster` = pierwsze zdjęcie tytułu; `Teaser` = pełny synopsis w języku strony, motyw sam go skraca), `Collections[]{Name, URL, Active}`, `AllURL`, `AllActive`. Ta sama strona służy do listy wszystkich tytułów i jednej kolekcji.
- `title` — `TitleVM`: `Name`, `Synopsis`, `Year`, `DurationMin`, `Images[]{URL, Alt}`, `Credits[]{Name, Role}` (rola już przetłumaczona kluczem `role.<klucz>`, inaczej surowa), `Collections[]`, `CatalogURL`.
- `notfound` — `NotFoundVM` (= `Base`, bez `Canonical`); status 404.

Zera (`Year`, `DurationMin` = 0) znaczą „nieznane”. Teksty tytułu bez tłumaczenia w danym języku przychodzą w całości w języku domyślnym.

## Funkcje szablonów

- `t "klucz"` — tekst w bieżącym języku (fallback: język domyślny, potem sam klucz).
- `asset "css/x.css"` — `/static/css/x.css?v=<hash zawartości pliku>`; brak pliku → błąd; ścieżka z `..` lub `/` → błąd.
- `url "trasa" [argument]` — adres w bieżącym języku: `home`, `catalog`, `collection <slug>`, `title <slug>`, `watch <slug>` (strona odtwarzacza, `/catalog/<slug>/watch`; strona przyjdzie w S5 PR 3c), `login`, `account`; zła trasa lub liczba argumentów → błąd.
- `media "plik.jpg"` — `/media/plik.jpg` (pliki z `VOD_MEDIA_DIR`).

Adresy: język domyślny bez prefiksu, pozostałe z `/<język>/`: `/catalog/`, `/catalog/<slug>`, `/collections/<slug>`. Aplikacja serwuje też `/sitemap.xml` (z alternatywami hreflang) i `/robots.txt`.

`pages/login.html` (konta widza): w trybie `form` pole `.Next` to adres strony odtwarzacza, na którą widz wraca po zalogowaniu (puste: strona konta). Motyw odsyła je w formularzu jako ukryte pole `next`, np. `{{ with .Next }}<input type="hidden" name="next" value="{{ . }}">{{ end }}`; bez tego pola logowanie działa, tylko widz trafia na stronę konta. Aplikacja przyjmuje wyłącznie adres strony odtwarzacza tej witryny i sprawdza go ponownie przed przekierowaniem. Kolejność wdrożenia: najpierw binarka, potem motyw z tym polem (starsza binarka go nie zna); wycofanie odwrotnie.

## Zasady plików

- Symlinki w katalogu motywu: aplikacja przyjmuje tylko te, które wskazują wewnątrz katalogu; nginx (serwuje `static/`) pomija każdy symlink pod katalogiem motywu i oddaje wtedy żądanie aplikacji (działa, ale wolniej), więc w `static/` lepiej ich nie używać. Sam katalog motywu może być symlinkiem (np. `/srv/vod/theme -> releases/x`).
- Wersja `?v=` obejmuje tylko pliki wskazane przez `asset`; fonty i obrazy z CSS nie są wersjonowane.
- `serve` renderuje wszystkie strony kontraktu przy starcie; brakujący asset lub błąd szablonu zatrzymuje start.
- Dotychczasowa lista języków w configu (`locales`, `VOD_LOCALES`) nie istnieje: listę definiuje `theme.yaml`, domyślny język `default_locale`. Stare klucze powodują błąd startu.

## Narzędzia

- `vod theme:check` — parsuje szablony, sprawdza pliki i kontrakt, renderuje strony na fixture'ach (kod ≠ 0 przy błędach).
- `vod theme:fixtures` — przykładowe view-modele (JSON).
- `vod theme:preview --addr :8081` — strony na fixture'ach, bez bazy; szablony przeładowywane przy każdym żądaniu.
- `vod doctor` — zgłasza niekompatybilny motyw.

Niekompatybilny `contract` → `serve` nie startuje. Zmiany szablonów i plików `static/` wymagają restartu `serve` (hash `?v=` liczy się przy starcie); do pracy nad motywem służy `theme:preview`.
