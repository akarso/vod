# Motyw `polonia`: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Cel:** ciemny, kinowy storefront Teatru Polonia: strona główna z wyróżnionym tytułem i rzędami, karty z szerokim zdjęciem i zajawką, strona tytułu z hero, pokazywalny klientowi przez `theme:preview`.

**Architektura:** kontrakt motywu w wersji 1 dostaje tylko nowe pola (`Card.Teaser`, `HomeVM.Featured`, `HomeVM.Rows`). Dane strony głównej wybiera `catalog/app` (reguła wyboru w `catalog/domain`), stronę główną renderuje adapter web katalogu; `platform/theme` nie zależy od katalogu. Motyw `polonia` leży w `themes/polonia/` (poza embedem) i nakłada się na `default` przez `VOD_THEME_DIR`.

**Stack:** Go, `html/template`, czysty CSS (bez JS do układu), fonty woff2 z fontsource (OFL), chromedp + axe w E2E.

**Spec:** `docs/superpowers/specs/2026-12-15-polonia-theme-design.md`

**PR-y:** zadania 1–3 = PR A (kontrakt, dane strony głównej, fixture'y, `default`); zadania 4–7 = PR B (motyw `polonia`). PR A działa i jest testowalny sam.

## Global Constraints

- `ContractVersion` zostaje `1`; tylko nowe pola, żadne istniejące pole nie zmienia nazwy ani znaczenia (`Card.Poster` zostaje).
- `platform/theme` nie importuje niczego z `internal/catalog`.
- Brak zewnętrznych CDN w runtime; fonty zvendorowane z SHA256 (ADR-005).
- Kolory `polonia`: `--bg #121212`, `--surface #1c1c1c`, `--border #2e2e2e`, `--text #f5f5f5`, `--muted #b3b3b3`, `--accent #df0900`, `--accent-dark #700500`. `--accent` nigdy jako kolor tekstu na `--bg`.
- Fonty: PT Serif 400/700 (nagłówki, nazwy), PT Sans 400/400 italic/700 (reszta); latin + latin-ext; `font-display: swap`; źródło `https://cdn.jsdelivr.net/npm/@fontsource/pt-sans@5.3.1/files/…` i `…/@fontsource/pt-serif@5.3.1/files/…`.
- Zdjęcia kart i hero: pierwsze zdjęcie tytułu, `aspect-ratio: 16 / 9`, `object-fit: cover`, `object-position: center 35%`.
- Wyróżniony: pierwszy opublikowany tytuł (kolejność repo: rok malejąco, slug) z co najmniej jednym zdjęciem; bez zdjęć w katalogu: pierwszy tytuł; pusty katalog: brak.
- Rzędy: kolekcje w kolejności repo, w każdej do 6 tytułów; kolekcje bez tytułów pominięte; brak rzędów z kolekcji przy niepustym katalogu → jeden rząd „Wszystkie tytuły” (do 6) z linkiem do katalogu.
- Serwis tylko dla Teatru Polonia: bez pola „teatr”.
- Bez atrap ceny, wypożyczenia, cytatów i playera.

## Review Focus

- **Katalog bez żadnego zdjęcia** (staging przed zdjęciami od klienta): strona główna nadal ma hero (ciemne tło `--surface` z nazwą), nie pusty `<img>` ani zepsuty układ. Test: zadanie 2 (`TestHome_NoImages`) i zadanie 5 (szablon: `{{ if .Featured.Poster }}`).
- **Tytuł bez tłumaczenia EN:** na `/en/` karta i hero pokazują nazwę i zajawkę PL w całości (nie mieszankę). Test: zadanie 2 (`TestHome_EnglishFallsBackToPolishWhole`).
- **Synopsis z HTML-em** (`Wesele <b>w</b> Bronowicach.`): zajawka escapowana. Test: zadanie 2 (`TestHome_PL` sprawdza `&lt;b&gt;`).
- **Długie nazwy i zajawki** (polskie znaki, jedno długie słowo): karta nie rozpycha siatki. Test: zadanie 5, fixture z nazwą 60+ znaków i `overflow-wrap: anywhere` sprawdzony ręcznie na 375 px.
- **Wyłączony JS i `prefers-reduced-motion`:** strony działają bez JS, hover nie skaluje zdjęcia przy reduced motion. Test: zadanie 7, E2E bez zależności od JS + ręczna kontrola w checklistcie.

---

### Task 1: Reguła wyboru strony głównej (domain + app)

**Files:**
- Modify: `internal/catalog/domain/domain.go` (nowa funkcja)
- Create: `internal/catalog/app/home.go`
- Test: `internal/catalog/domain/domain_test.go`, `internal/catalog/app/service_test.go`

**Interfaces:**
- Produces:
  - `func Featured(titles []domain.Title) (domain.Title, bool)` w `catalog/domain`.
  - W `catalog/app`: `type Home struct { Featured *domain.Title; Rows []HomeRow }`, `type HomeRow struct { Collection *domain.Collection /* nil = wszystkie tytuły */; Titles []domain.Title }`, `const HomeRowSize = 6`, `func (s *Service) Home(ctx context.Context) (Home, error)`.

- [ ] **Step 1: Testy domeny** (`domain_test.go`):
  - `TestFeatured_FirstWithImage`: `[{Slug:a}, {Slug:b, Images:["b.jpg"]}, {Slug:c, Images:["c.jpg"]}]` → `b, true`.
  - `TestFeatured_NoImagesTakesFirst`: `[{a},{b}]` → `a, true`.
  - `TestFeatured_Empty`: `nil` → `_, false`.
- [ ] **Step 2:** `go test ./internal/catalog/domain/ -run Featured` → FAIL (undefined: Featured).
- [ ] **Step 3:** `Featured` w `domain.go` (pętla po kolejności wejścia).
- [ ] **Step 4:** test → PASS.
- [ ] **Step 5: Testy serwisu** (`service_test.go`, istniejący fake repo; dopisz brakujące pola fake'a):
  - `TestHome_RowsPerCollectionCappedAt6`: kolekcja `dramat` z 8 tytułami, `komedia` z 2 → 2 rzędy, `len(Rows[0].Titles)==6`, `Rows[0].Collection.Slug=="dramat"`.
  - `TestHome_NoCollectionsGivesAllTitlesRow`: 3 tytuły, 0 kolekcji → 1 rząd, `Collection==nil`, 3 tytuły.
  - `TestHome_EmptyCatalog`: → `Featured==nil`, `len(Rows)==0`.
  - `TestHome_FeaturedFollowsDomainRule`: pierwszy tytuł bez zdjęcia, drugi ze zdjęciem → `Featured.Slug` drugiego.
- [ ] **Step 6:** `go test ./internal/catalog/app/ -run Home` → FAIL.
- [ ] **Step 7:** `Service.Home` w `home.go`: `ListPublished(ctx,"")`, `ListCollections`, dla każdej kolekcji `ListPublished(ctx, slug)` obcięte do `HomeRowSize`; puste pominięte; brak rzędów i niepusty katalog → rząd „wszystkie” z pierwszymi 6. Błąd repo zwracany bez częściowego wyniku.
- [ ] **Step 8:** `go test ./internal/catalog/...` → PASS.
- [ ] **Step 9: Commit** `feat(catalog): wybór wyróżnionego tytułu i rzędów strony głównej`

### Task 2: Kontrakt i strona główna w adapterze katalogu

**Files:**
- Modify: `internal/platform/theme/viewmodel.go`, `internal/catalog/adapters/web/web.go`, `web/themes/default/pages/home.html`, `web/themes/default/locales/{pl,en}.yaml`, `docs/theme-contract.md`
- Test: `internal/catalog/adapters/web/web_test.go`

**Interfaces:**
- Consumes: `app.Service.Home`, `app.Home`, `app.HomeRow` (zadanie 1).
- Produces:
  - `theme.Card` + `Teaser string` (pełny synopsis w języku strony; pusty gdy brak).
  - `theme.HomeVM{ Base; Featured *Card; Rows []HomeRow }`, `theme.HomeRow{ Heading string; URL string; Titles []Card }` (`URL` = strona kolekcji lub katalog dla rzędu „wszystkie”).
  - Klucze i18n w `default/locales/{pl,en}.yaml`: `home.all_titles` („Wszystkie tytuły” / „All titles”), `home.see_all` („Zobacz wszystkie” / „See all”), `home.featured` („Polecamy” / „Featured”), `home.view` („Zobacz” / „View”).
  - W adapterze: `func card(e *theme.Engine, loc, def string, t domain.Title) theme.Card` używana przez `list` i `home`.

- [ ] **Step 1: Testy** (`web_test.go`, istniejący `doc` + `setup`):
  - `TestHome_PL`: `GET /` → 200; body zawiera `Wesele` (wyróżniony), nagłówek rzędu `Dramat`, link `/collections/dramat`, zajawkę `Wesele &lt;b&gt;w&lt;/b&gt; Bronowicach.`.
  - `TestHome_EN`: `GET /en/` → `The Wedding`, `Drama`.
  - `TestHome_EnglishFallsBackToPolishWhole`: `GET /en/` zawiera `Lalka` (tytuł bez EN) i nie zawiera pustej karty.
  - `TestHome_NoImages`: osobny seed bez `images` → 200, hero z nazwą pierwszego tytułu, brak `<img` w hero.
  - `TestHome_EmptyCatalog`: seed bez tytułów → 200, zawiera tekst `home.headline` („Spektakle i filmy online”).
  - `TestCatalogList` (istniejący) rozszerz: karta ma zajawkę.
- [ ] **Step 2:** `go test ./internal/catalog/adapters/web/ -run Home` → FAIL.
- [ ] **Step 2a:** `default/pages/home.html`: minimalne użycie nowych pól, żeby testy widziały dane: `{{ with .Featured }}<h2>{{ .Name }}</h2>{{ end }}` i `{{ range .Rows }}<h2><a href="{{ .URL }}">{{ .Heading }}</a></h2>{{ range .Titles }}<p>{{ .Name }} {{ .Teaser }}</p>{{ end }}{{ end }}`, dotychczasowa treść gdy oba puste. Zadanie 3 zamienia to na docelowy markup. Golden `home.*.html` bez zmian (puste pola).
- [ ] **Step 3:** Pola kontraktu w `viewmodel.go`; `card(...)`; `func (h handler) home(loc string) http.HandlerFunc` buduje `e.HomeVM(loc, h.SiteName)` i dokłada `Featured`/`Rows`; `Mount` rejestruje `r.Get(e.HomePath(loc), h.home(loc))` dla każdego języka. `theme.Handler` zostaje bez zmian (pusta strona główna dla motywu bez bazy; w `serve` trasa katalogu jest dokładniejsza niż `/*`).
- [ ] **Step 4:** `go test ./internal/...` → PASS (golden `home.*.html` nie zmieniają się, bo `HomeVM` z pustymi polami renderuje to samo).
- [ ] **Step 5:** `docs/theme-contract.md`: `home` — `HomeVM`: `Featured *Card` (może być nil), `Rows[]{Heading, URL, Titles[]}`; `Card` + `Teaser`.
- [ ] **Step 6: Commit** `feat(catalog): strona główna z wyróżnionym tytułem i rzędami`

### Task 3: Fixture'y, placeholdery, podgląd i motyw `default`

**Files:**
- Modify: `internal/platform/theme/engine.go` (`Fixture`), `internal/platform/theme/preview.go`, `web/themes/default/pages/{home,catalog}.html`
- Create: `web/themes/default/partials/card.html`, `web/themes/default/static/preview/title-{1..6}.jpg`, `internal/platform/theme/testdata/golden/home_rows.{pl,en}.html`
- Test: `internal/platform/theme/engine_test.go`, `internal/platform/theme/http_test.go`

**Interfaces:**
- Consumes: pola kontraktu z zadania 2.
- Produces: `Fixture("home", loc)` zwraca `HomeVM` z `Featured` i 2 rzędami; `Fixture("catalog")` 6 kart; `Fixture("title")` 3 zdjęcia i 3 twórców. Obrazy fixture'ów: `/static/preview/title-N.jpg` (N = 1..6). `partials/card.html` dostaje `Card`.

- [ ] **Step 1: Placeholdery** (1920×1080, ciemne, różne odcienie, każdy < 150 KB):
  ```bash
  for n in 1 2 3 4 5 6; do ffmpeg -loglevel error -f lavfi -i "gradients=s=1920x1080:c0=0x1c1c1c:c1=0x3a0a08:seed=$n:speed=0" -frames:v 1 -q:v 8 web/themes/default/static/preview/title-$n.jpg; done
  ls -l web/themes/default/static/preview/
  ```
- [ ] **Step 2: Testy:**
  - `TestRenderHomeFixture_Golden` (`home_rows.pl.html`, `home_rows.en.html`, `-update` przy pierwszym uruchomieniu, przejrzyj ręcznie).
  - `TestFixture_HomeHasFeaturedAndRows`: `Featured != nil`, `len(Rows)==2`, każdy rząd 1..6 kart, każda karta ma `Poster` z prefiksem `/static/preview/`.
  - `TestFixture_TextsDifferPerLocale`: nazwa pierwszej karty PL ≠ EN.
  - `TestPreview_HomeUsesFixture` (`http_test.go` albo nowy `preview_test.go`): `PreviewHandler` `GET /` zawiera nazwę wyróżnionego z fixture'a; `GET /static/preview/title-1.jpg` → 200 `image/jpeg`.
- [ ] **Step 3:** `go test ./internal/platform/theme/` → FAIL.
- [ ] **Step 4:** Fixture'y: 6 fikcyjnych tytułów (nazwy PL/EN różne, w tym jedna nazwa 60+ znaków; synopsis 2–4 zdania; rok; czas; zdjęcia `title-N.jpg`), kolekcje „Dramat”/„Komedia” (EN: Drama/Comedy). Wspólny pomocnik `func (e *Engine) fixtureCards(locale string) []Card`. `PreviewHandler` rejestruje stronę główną każdego języka przez `serve("home", loc)` przed `base`.
- [ ] **Step 5:** `default`: `partials/card.html` (obraz lub `poster-empty`, nazwa, `<p class="teaser">` gdy `.Teaser`, meta); `catalog.html` używa partiala; `home.html`: gdy `.Featured` — sekcja z nazwą, zajawką i linkiem `home.view`; `range .Rows` — `<h2>`, link `home.see_all` do `.URL`, lista kart; gdy brak `Featured` i `Rows` — dotychczasowa treść. CSS `default`: tylko `.teaser` (kolor `#595959`) i odstępy; wygląd zostaje jasny.
- [ ] **Step 6:** `go test ./internal/... && go build -o bin/vod ./cmd/vod && ./bin/vod theme:check` → PASS, kod 0.
- [ ] **Step 7:** E2E: `writePNG` w `e2e/e2e_test.go` generuje 1600×900 (poziome), `go test -count=1 -tags e2e ./e2e/` → PASS (strona główna w `TestViewerJourney`: dopisz `axe(t, ctx, c.loc+" home")`).
- [ ] **Step 8: Commit** `feat(theme): bogate fixture'y, podgląd strony głównej, karta z zajawką w default`
- [ ] **Step 9: PR A** (opis wg szablonu z CLAUDE.md: po polsku, krótko, bez ścieżek i nazw funkcji).

### Task 4: Szkielet `polonia`: manifest, fonty, tokeny, layout

**Files:**
- Create: `themes/polonia/theme.yaml`, `themes/polonia/static/fonts/{*.woff2,OFL.txt,VENDOR.md}`, `themes/polonia/static/css/theme.css`, `themes/polonia/layouts/base.html`, `themes/polonia/partials/{header,footer}.html`
- Modify: `Makefile` (`vendor-check`, `check`), `.github/workflows/ci.yml` (theme:check polonia, sumy fontów)

**Interfaces:**
- Produces: tokeny CSS (Global Constraints) i klasy bazowe używane w zadaniach 5–6: `.wrap` (max 1400 px, padding boczny), `.button` (tło `--accent`, hover `--accent-dark`, biały tekst), `.kicker` (PT Sans 700, 0.8rem, wersaliki, `letter-spacing: .08em`), `.muted`. `@font-face` dla rodzin `PT Serif` i `PT Sans`.

- [ ] **Step 1: Fonty** (10 plików: pt-sans latin/latin-ext × 400-normal, 400-italic, 700-normal; pt-serif latin/latin-ext × 400-normal, 700-normal):
  ```bash
  cd themes/polonia/static/fonts
  for w in 400-normal 400-italic 700-normal; do for s in latin latin-ext; do curl -sfO "https://cdn.jsdelivr.net/npm/@fontsource/pt-sans@5.3.1/files/pt-sans-$s-$w.woff2"; done; done
  for w in 400-normal 700-normal; do for s in latin latin-ext; do curl -sfO "https://cdn.jsdelivr.net/npm/@fontsource/pt-serif@5.3.1/files/pt-serif-$s-$w.woff2"; done; done
  curl -sf -o OFL.txt https://cdn.jsdelivr.net/npm/@fontsource/pt-sans@5.3.1/LICENSE
  sha256sum *.woff2 OFL.txt
  ```
  `VENDOR.md` w formacie `web/vendor/VENDOR.md` (nagłówek kolumny `plik`; wiersz na każdy plik, w tym `OFL.txt`).
- [ ] **Step 2:** `scripts/verify-vendor.sh themes/polonia/static/fonts` → kod 0. Dopisz to wywołanie do `Makefile` (`vendor-check`) i do kroku „vendored JS checksums” w CI.
- [ ] **Step 3:** `theme.yaml`: `name: polonia`, `version: 0.1.0`, `contract: 1`, `extends: default`, `locales: [pl, en]`. `@font-face` z `unicode-range` latin / latin-ext (wartości z plików CSS fontsource 5.3.1). Layout jak `default` + `<link rel="preload" as="font" type="font/woff2" crossorigin>` dla `pt-sans-latin-400-normal.woff2`. Nagłówek: nazwa serwisu (PT Serif 700), menu, przełącznik języka, tło `--bg`, dolna linia `--border`. Stopka: nazwa, `footer.text`, przełącznik języka, `--muted`. Focus: `outline: 2px solid #fff; outline-offset: 2px`. Skip link widoczny przy focusie.
- [ ] **Step 4:** `go build -o bin/vod ./cmd/vod && VOD_THEME_DIR=themes/polonia ./bin/vod theme:check` → kod 0. Dopisz to do `Makefile` (`check`) i CI (krok theme:check).
- [ ] **Step 5:** Ręcznie: `VOD_THEME_DIR=themes/polonia ./bin/vod theme:preview` — nagłówek, stopka, fonty ładują się (DevTools: brak zapytań poza localhost).
- [ ] **Step 6: Commit** `feat(theme): szkielet motywu polonia — fonty, kolory, nagłówek i stopka`

### Task 5: Strona główna, karta, katalog

**Files:**
- Create: `themes/polonia/pages/home.html`, `themes/polonia/pages/catalog.html`, `themes/polonia/partials/card.html`
- Modify: `themes/polonia/static/css/theme.css`

**Interfaces:**
- Consumes: `HomeVM`, `HomeRow`, `Card.Teaser` (zadanie 2), klasy z zadania 4, klucze `home.*` (zadanie 2).

- [ ] **Step 1: Hero strony głównej:** gdy `.Featured`: sekcja pełnej szerokości, `min-height: 70vh` od 768 px (poniżej `aspect-ratio: 16/9`), zdjęcie `object-fit: cover; object-position: center 35%`, gradient od dołu do `--bg`; na nim `.kicker` `home.featured`, H1 (PT Serif 700, `clamp(2.5rem, 5vw, 4.5rem)`, interlinia 1.05), zajawka (`-webkit-line-clamp: 2`, max 70ch), `.button` `home.view` → `.Featured.URL`. Gdy brak `.Featured.Poster`: tło `--surface`, bez `<img>`. Gdy brak `.Featured` i `.Rows`: nagłówek, lead i przycisk do katalogu.
- [ ] **Step 2: Rzędy:** `<section>` na rząd: `<h2>` (PT Serif) + link `home.see_all` do `.URL` po prawej; siatka kart 3 / 2 / 1 kolumny (≥1024 / ≥640 / mniej), odstęp 1.5rem.
- [ ] **Step 3: Karta** (`partials/card.html`): cała karta jednym `<a>`; zdjęcie 16:9 (`loading="lazy"`, `alt=""` bo nazwa jest obok) lub `--surface` z nazwą; nazwa PT Serif 1.4rem / 1.15, `overflow-wrap: anywhere`; zajawka `--muted` 2 linie; meta `rok · N min`. Hover/focus: zdjęcie `scale(1.03)` (w `@media (prefers-reduced-motion: no-preference)`), czerwone podkreślenie nazwy (`text-decoration-color: var(--accent)`).
- [ ] **Step 4: Katalog:** nagłówek strony, chipy kolekcji (aktywny: tło `--accent`, biały tekst; reszta obramowanie `--border`), siatka kart jak w rzędach; pusty katalog: `catalog.empty`.
- [ ] **Step 5:** `VOD_THEME_DIR=themes/polonia ./bin/vod theme:check` → kod 0; ręcznie w `theme:preview` na 375 / 768 / 1280 / 1920 px: hero, rzędy, długa nazwa z fixture'a nie rozpycha siatki.
- [ ] **Step 6: Commit** `feat(theme): polonia — strona główna, karty i katalog`

### Task 6: Strona tytułu, logowanie, konto, 404

**Files:**
- Create: `themes/polonia/pages/{title,login,account,notfound}.html`
- Modify: `themes/polonia/static/css/theme.css`

**Interfaces:**
- Consumes: `TitleVM`, `LoginVM`, `AccountVM`, `NotFoundVM` (bez zmian), klasy z zadania 4.

- [ ] **Step 1: Tytuł:** hero 16:9 pełnej szerokości z `index .Images 0` (max wysokość 80vh, kadr jak w kartach, gradient), na dolnej części: link powrotny `← nav.catalog`, H1, meta; pod hero w `.wrap`: synopsis (max 70ch, 1.0625rem / 1.6), twórcy (siatka `rola` w `--muted` → nazwisko), galeria pozostałych zdjęć (`slice .Images 1`, z ich `Alt`), chipy kolekcji. Bez zdjęć: nagłówek bez hero.
- [ ] **Step 2: Logowanie / konto / 404:** wyśrodkowany panel `--surface`, max 28rem; pola: tło `--bg`, obramowanie `--border`, focus biały; `.button`; komunikaty `role="status"` / `role="alert"` bez zmian semantyki z `default`.
- [ ] **Step 3:** `VOD_THEME_DIR=themes/polonia ./bin/vod theme:check` → kod 0; ręcznie w `theme:preview`: `/catalog/sample`, `/account/login`, `/account`, nieistniejący adres; Tab przez nagłówek i formularz.
- [ ] **Step 4: Commit** `feat(theme): polonia — strona tytułu, logowanie, konto i 404`

### Task 7: E2E, dokumentacja, roadmapa

**Files:**
- Modify: `e2e/e2e_test.go`, `deploy/README.md`, `docs/theme-contract.md` (sekcja o motywie instalacji, jeśli potrzebna), `/home/karolk/Documents/projects/duperele/teatr_polonia/docs/VOD/ROADMAP.md` (poza repo, §S12)

**Interfaces:**
- Consumes: `startWith(t, extra []string)` z E2E; motyw z zadań 4–6.

- [ ] **Step 1: Test** `TestPoloniaTheme` (`e2e_test.go`): `startWith(t, []string{"VOD_THEME_DIR=" + <abs ścieżka do themes/polonia>})`; dla `pl` i `en`: strona główna, katalog, strona tytułu `wesele` — `axe(...)` bez naruszeń; strona główna zawiera hero z nazwą wyróżnionego; obliczony `font-family` H1 zawiera `PT Serif` (`chromedp.Evaluate("getComputedStyle(document.querySelector('h1')).fontFamily")`); `document.querySelectorAll('script[src^="http"]').length == 0`.
- [ ] **Step 2:** `go test -count=1 -tags e2e ./e2e/ -run Polonia` → PASS (najpierw FAIL, jeśli axe wykryje kontrast: popraw CSS, nie test).
- [ ] **Step 3:** `deploy/README.md`: jak wgrać `themes/polonia` do `./themes` (docker) / `/srv/vod/theme` (systemd) i zrestartować `vod`; zdjęcia tytułów: pierwsze poziome ~1920×1080, JPEG do ~400 KB; dla stagingu przed zdjęciami od klienta: polecenie `ffmpeg` z zadania 3 (Step 1) zapisuje poziome placeholdery do `VOD_MEDIA_DIR`, a `seed.yaml` wskazuje je jako pierwsze zdjęcie. ROADMAP §S12: „runda 1 motywu `polonia` zrobiona wcześniej (2026-12); S12: akceptacja, logo, e-maile, receiver, strony prawne”.
- [ ] **Step 4:** `make check` → kod 0.
- [ ] **Step 5: Commit** `docs(theme): wdrożenie motywu polonia, roadmapa S12; e2e motywu`
- [ ] **Step 6: PR B** (opis wg szablonu z CLAUDE.md; w Uwagach: placeholdery do czasu zdjęć od klienta, logo po dostarczeniu).
