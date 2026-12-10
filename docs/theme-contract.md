# Kontrakt motywu — wersja 1

Motyw to katalog (`VOD_THEME_DIR`) nałożony plik po pliku na motyw `default` z binarki. Brakujący plik → bierze się z `default`.

## Pliki

```text
theme.yaml          name, version, contract: 1, locales: [pl, en]  (wymagany, kompletny)
layouts/base.html   wymagany; definiuje blok "content"
pages/home.html     wymagany; {{ define "content" }}…{{ end }}
partials/*.html     dostępne przez {{ template "partials/<plik>.html" . }}
locales/<kod>.yaml  klucze nadpisują/uzupełniają bazowe (zagnieżdżone klucze → "a.b")
static/             serwowane pod /static/
```

## View-modele

Wszystkie strony dostają `Base`: `SiteName`, `Locale`, `Title`, `AltLocales[]{Locale, Name, URL}`.
`home` dostaje `HomeVM` (= `Base`).

## Funkcje szablonów

- `t "klucz"` — tekst w bieżącym języku (fallback: język domyślny, potem sam klucz).
- `asset "css/x.css"` — `/static/css/x.css?v=<hash zawartości pliku>`; brak pliku → błąd; ścieżka z `..` lub `/` → błąd.
- `url "home"` — adres strony w bieżącym języku.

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
