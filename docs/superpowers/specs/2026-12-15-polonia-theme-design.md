# Motyw `polonia` — ciemny, kinowy storefront (projekt)

Data: 2026-12-15 · Track F (część S12 wyciągnięta wcześniej, równolegle do S0/S4)

## Po co

- Klient czeka na nagranie do PoC (S0) i chce zobaczyć postęp. Najbardziej widoczny postęp to wygląd serwisu dla widza.
- Inspiracja klienta: NT at Home (ntathome.com) i lista „Online” National Theatre. Klientowi podoba się **ciemny, kinowy klimat i duże zdjęcia**. Typografia prosta, ale ma dawać wrażenie profesjonalnego serwisu.
- Prezentacja klientowi przez `vod theme:preview` (bez bazy i wideo) oraz na stagingu z prawdziwymi tytułami z seeda.
- Ten motyw jest rundą 1 projektu z S12 (S12 przewiduje do 2 rund akceptacji).

## Cele

- Motyw `polonia` (`extends: default`) w ciemnej kolorystyce z marką Teatru Polonia (kolory i fonty z teatrpolonia.pl).
- Strona główna z dużym zdjęciem wyróżnionego tytułu i rzędami tytułów; dziś strona główna nie dostaje żadnych tytułów.
- Karty tytułów z szerokim zdjęciem, tytułem i dwulinijkowym zajawieniem.
- Strona tytułu z szerokim zdjęciem (hero) na całą szerokość.
- Ostylowane wszystkie strony kontraktu: home, catalog, title, login, account, notfound.
- Bogatsze dane podglądu: około 6 tytułów ze zdjęciami, żeby `theme:preview` wyglądał jak prawdziwy serwis.

## Poza zakresem

- Cena, przycisk „Wypożycz na 48 h”, cytaty z recenzji, dostępność („od 1 marca”), strona playera. Należą do S5–S7; nie przesądzamy teraz ich view-modeli.
- Zakładki „według daty / miejsca” z listy NT: jeden teatr online ich nie potrzebuje.
- Osobne pole „zajawka” i osobny „szeroki obraz” w bazie; przyjdą z edycją tytułu w S4, jeśli będą potrzebne.
- Ostylowanie e-maili i Cast receivera (S12/S9). Panel admina (nie podlega motywom).
- Och-Teatr: na razie serwis tylko dla Teatru Polonia (decyzja klienta, 2026-12-15). Bez pola „teatr” przy tytule i bez etykiety teatru na karcie; wspólny katalog dwóch scen to osobna decyzja w przyszłości.
- Logo klienta: do czasu dostarczenia nazwa serwisu w PT Serif jako znak słowny.

## Antycele

- Kopia NT: żadnych nazw, logo, zdjęć, tekstów ani kolorów NT (`#ff3200`, Helvetica Now). Bierzemy tylko układ: szeroki hero, krótkie zajawki, duże karty, mało tekstu.
- Atrapy przycisków, które nic nie robią.
- Karuzele i JS do układu. Strona ma działać bez JS (Alpine tylko tam, gdzie już jest).
- Fonty lub skrypty z zewnętrznych CDN (ADR-005).

## Ograniczenia

- Kontrakt motywu w wersji 1 (`docs/theme-contract.md`); zmiany wyłącznie **dodające pola**, `ContractVersion` zostaje 1. Motyw `default` dalej działa bez zmian po stronie motywu.
- Motyw dostaje view-modele, nigdy encje domeny (ADR-001). Warstwa `platform/theme` nie zależy od `catalog`.
- Wszystko zvendorowane, z SHA256 (ADR-005). Fonty na licencji OFL, z plikiem licencji.
- `html/template`, autoescape. Dostępność: kontrast WCAG AA, widoczny focus, działający skip link; axe bez błędów.
- Polskie znaki (ą, ę, ł, ś, ż, ź, ć, ń, ó) w obu fontach.
- Fonty i obrazy z CSS nie mają hasha `?v=`: nazwy plików fontów zawierają wersję.

## Podejścia

1. **Tylko CSS w `polonia`.** Kolory i fonty na istniejących szablonach. Około dnia pracy. Strona główna zostaje bez zdjęć, karty z pionowym plakatem: nie daje kinowego klimatu, którego chce klient. Odrzucone.
2. **Szablony i CSS `polonia` plus małe rozszerzenie kontraktu (wybrane).** Strona główna dostaje wyróżniony tytuł i rzędy, karty dostają zajawkę, podgląd dostaje bogate fixture'y. Prawdziwa strona główna wypełnia się z katalogu, więc to nie tylko demo.
3. **Jak 2 plus atrapy ceny, wypożyczenia i cytatów.** Odrzucone: przesądza view-modele S5–S7 i daje przyciski bez działania.

Wybrano 2, z wnioskami z listy NT: siatka 3 kolumn, zajawka na 2 linie, cała karta jako jeden link.

## Decyzje

### Kolory (tokeny CSS w `themes/polonia/static/css/theme.css`)

| token | wartość | użycie |
|---|---|---|
| `--bg` | `#121212` | tło strony |
| `--surface` | `#1c1c1c` | karty, pola formularzy |
| `--border` | `#2e2e2e` | linie, obramowania |
| `--text` | `#f5f5f5` | tekst główny |
| `--muted` | `#b3b3b3` | metadane, opisy |
| `--accent` | `#df0900` | przyciski (tło), aktywna kolekcja, podkreślenia przy hover |
| `--accent-dark` | `#700500` | hover przycisku |

- Czerwień `#df0900` i `#700500` to kolory teatrpolonia.pl. Biały tekst na `#df0900` ma kontrast około 5:1 (AA).
- `--accent` **nie** służy jako kolor zwykłego tekstu ani linków na ciemnym tle (kontrast około 3,9:1, za mało dla tekstu). Linki są białe, podkreślone; hover dodaje czerwone podkreślenie.
- Focus: biały obrys 2 px z odstępem 2 px, na wszystkim, co da się kliknąć.

### Typografia

- **PT Serif** 400 i 700: nazwa serwisu, nagłówki, nazwy tytułów. **PT Sans** 400, 400 italic i 700: wszystko inne. To fonty teatrpolonia.pl (OFL).
- Pliki woff2 z podzbiorami latin i latin-ext, w `themes/polonia/static/fonts/`, z sumami SHA256 i licencją OFL obok. `font-display: swap`.
- Źródło (decyzja autora): gotowe pliki woff2 z przypiętego wydania pakietów `@fontsource/pt-sans` i `@fontsource/pt-serif`, pobrane z jsDelivr (jak `alpine.min.js`). Bez własnego subsetowania: nie dokładamy narzędzia spoza Go. Tabela wersja / źródło / SHA256 w `themes/polonia/static/fonts/VENDOR.md`; weryfikacja w CI tym samym skryptem co `web/vendor` (wykonawca dopasowuje skrypt lub układ katalogu).
- Skala: tekst 1.0625rem, interlinia 1.6. H1 w hero `clamp(2.5rem, 5vw, 4.5rem)`, interlinia 1.05. Nazwa na karcie 1.4rem, interlinia 1.15. Etykiety (np. kolekcja nad tytułem) PT Sans 700, 0.8rem, wersaliki, `letter-spacing: .08em`.
- Treść maksymalnie 1400 px szerokości; tekst ciągły (synopsis) maksymalnie około 70 znaków w linii.

### Strony

```text
STRONA GŁÓWNA
┌───────────────────────────────────────────────┐
│ Teatr Polonia      Katalog  Konto      PL EN  │  nagłówek, tło --bg
├───────────────────────────────────────────────┤
│ ███████ zdjęcie wyróżnionego tytułu 16:9 ████ │  hero na całą szerokość,
│ ███ gradient od dołu do --bg █████████████████│  wys. ~70vh (mobile: 16:9)
│  KOLEKCJA                                     │
│  Nazwa Tytułu  (PT Serif, duża)               │
│  Zajawka na 2 linie…                          │
│  [ Zobacz ]                                   │  link do strony tytułu
├───────────────────────────────────────────────┤
│ Nazwa kolekcji                Zobacz wszystkie│  rząd = do 6 kart,
│ ┌──────┐ ┌──────┐ ┌──────┐                    │  siatka 3/2/1 kolumny
│ │ 16:9 │ │ 16:9 │ │ 16:9 │                    │
│ └──────┘ └──────┘ └──────┘                    │
│ Tytuł    Tytuł    Tytuł                       │
│ zajawka… zajawka… zajawka…                    │
│ 2019 · 95 min                                 │
└───────────────────────────────────────────────┘
```

- **Nagłówek:** nazwa serwisu (PT Serif), menu (Katalog, Konto gdy konta włączone), przełącznik języka. Pełne tło `--bg`, bez przezroczystości i bez JS.
- **Strona główna:** hero z wyróżnionym tytułem (pierwsze zdjęcie przycięte do kadru, `object-fit: cover`, gradient do `--bg` pod tekstem). Pod nim rząd na każdą kolekcję (do 6 kart, link „Zobacz wszystkie” do strony kolekcji). Bez kolekcji: jeden rząd „Wszystkie tytuły”. Bez tytułów: dotychczasowy nagłówek, lead i przycisk do katalogu.
- **Karta:** zdjęcie 16:9 (pierwsze zdjęcie tytułu, przycięte; brak zdjęcia → ciemny prostokąt `--surface` z nazwą), nazwa (PT Serif), zajawka (synopsis przycięty CSS-em do 2 linii, `line-clamp`), metadane (rok · czas). Cała karta to jeden link. Hover: lekkie przybliżenie zdjęcia (`transform: scale(1.03)`, wyłączone przy `prefers-reduced-motion`) i czerwone podkreślenie nazwy.
- **Katalog i kolekcja:** nagłówek strony, filtr kolekcji jako „chipy” (aktywny: tło `--accent`), siatka kart 3/2/1 kolumny.
- **Strona tytułu:** hero 16:9 na całą szerokość (pierwsze zdjęcie), pod nim lub na dolnej części hero: nazwa (H1), metadane, synopsis. Dalej twórcy (siatka rola → nazwisko, rola w `--muted`), galeria pozostałych zdjęć, chipy kolekcji, link powrotny do katalogu.
- **Logowanie, konto, 404:** wyśrodkowany panel na `--surface`, pola z obramowaniem `--border`, przycisk w `--accent`.
- **Stopka:** nazwa serwisu, tekst stopki, przełącznik języka; `--muted` na `--bg`.

### Zdjęcia (ryzyko pokazu)

- Cały układ przycina **pierwsze zdjęcie** tytułu do 16:9. Pionowy plakat jako pierwsze zdjęcie wygląda w hero źle; to największe ryzyko pokazu klientowi.
- Wymaganie (decyzja autora): pierwsze zdjęcie tytułu poziome, około 1920×1080, JPEG do ~400 KB. Nie ma kroku zmiany rozmiaru: oryginał idzie prosto z `/media/`. Zmniejszanie i warianty rozmiarów to osobna praca (S4 lub później).
- Kadr: `object-position: center 35%` (twarze zwykle w górnej części kadru), w karcie i w hero.
- Staging do pokazu: seed (`seed.yaml` + `VOD_MEDIA_DIR`) dostaje poziome zdjęcia; do czasu zdjęć od klienta placeholdery w tym formacie. Test E2E dostaje poziome obrazy testowe zamiast 200×300.

### Rozszerzenie kontraktu (wersja 1, tylko nowe pola)

- `Card` dostaje `Teaser string`: pełny synopsis w danym języku (motyw sam go skraca), pusty gdy brak.
- `HomeVM` dostaje:
  - `Featured *Card`: wyróżniony tytuł; `nil` gdy katalog pusty;
  - `Rows []HomeRow`, gdzie `HomeRow{Heading string; URL string; Titles []Card}`. `URL` prowadzi do strony kolekcji (pusty dla rzędu „Wszystkie tytuły”, wtedy link do katalogu).
- **Wyróżniony tytuł:** pierwszy tytuł z listy wszystkich opublikowanych (dzisiejsza kolejność: rok malejąco, potem slug), który ma zdjęcie; gdy żaden nie ma zdjęcia, pierwszy z listy. Ręczny wybór przez admina przyjdzie z edycją tytułów (S4).
- **Rzędy:** kolekcje w kolejności `position`, w każdej do 6 tytułów w kolejności kolekcji; kolekcje bez opublikowanych tytułów pomijane.
- **Kto wypełnia:** strona główna przechodzi do adaptera web katalogu (on ma już katalog, kolekcje i tytuły); `platform/theme` zostaje bez zależności od katalogu. Sposób przeniesienia (trasa w adapterze katalogu lub dostawca danych przekazany do `theme.Handler`) zostawiamy wykonawcy, byle warstwy zostały zachowane i `theme:preview` dalej działał bez bazy.
- `docs/theme-contract.md` opisuje nowe pola.

### Motyw `default`

- Szablony `default` dostają minimalne użycie nowych pól (prosta lista wyróżnionego i rzędów na stronie głównej, zajawka na karcie), żeby kontrakt był sprawdzany przez golden testy. Wygląd `default` zostaje jasny i neutralny.

### Dane podglądu

- Fixture'y (`Engine.Fixture`) dostają około 6 fikcyjnych tytułów (nazwy, synopsis PL/EN, rok, czas, 2–3 twórców), 2 kolekcje i obrazy. Tytuły fikcyjne, nie prawdziwy repertuar.
- Obrazy fixture'ów: pliki motywu pod `static/preview/title-1.jpg` … `title-6.jpg`. `default` ma ciemne neutralne placeholdery (małe pliki); `polonia` może je nadpisać zdjęciami od klienta bez przebudowy binarki. Do czasu zdjęć od klienta `polonia` używa placeholderów z `default`.

### Gdzie leży motyw

- `themes/polonia/` w repozytorium, poza embedem; na serwerze kopiowany do `VOD_THEME_DIR` (`/srv/vod/theme`, jak w `deploy/`).
- `theme.yaml`: `name: polonia`, `version: 0.1.0`, `contract: 1`, `extends: default`, `locales: [pl, en]` (plik kompletny, jak wymaga kontraktu).
- Nadpisuje: `layouts/base.html` (preload fontu), `partials/header.html`, `partials/footer.html`, wszystkie `pages/*.html`, `static/css/theme.css`, `static/fonts/*`, ewentualnie `locales/*.yaml` dla tekstów strony głównej.

### Testy i CI

- Golden testy `default` zaktualizowane o nowe pola.
- Testy jednostkowe wyboru wyróżnionego tytułu i rzędów (z obrazem / bez, pusta kolekcja, pusty katalog).
- CI: `vod theme:check` także z `VOD_THEME_DIR=themes/polonia`; weryfikacja SHA256 fontów tym samym skryptem co `web/vendor`.
- E2E (chromedp + axe) na stronie głównej, katalogu i stronie tytułu w motywie `polonia`.
- Ręcznie: `theme:preview` z `polonia`, szerokości 375, 768, 1280, 1920 px; klawiatura (Tab przez nagłówek, karty, formularz logowania).

### Roadmapa i dokumentacja

- ROADMAP: w S12 adnotacja, że runda 1 motywu `polonia` powstała wcześniej; S12 zostaje na akceptację, logo, e-maile, receiver i strony prawne.
- `docs/theme-contract.md`: nowe pola. `deploy/README.md`: jak wgrać `themes/polonia` do `VOD_THEME_DIR`.

## Zostawione wykonawcy

- Dokładne odstępy, cienie, wysokość hero na różnych ekranach, wygląd chipów, przejścia.
- Sposób przeniesienia strony głównej do adaptera katalogu (z zachowaniem warstw).
- Format i rozmiar placeholderów, liczba fixture'ów (około 6).
- Podział na PR-y; propozycja: (1) kontrakt + dane strony głównej + fixture'y + `default`, (2) motyw `polonia`.
