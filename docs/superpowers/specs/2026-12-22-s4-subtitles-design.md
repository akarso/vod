# S4 PR 5 — napisy WebVTT i `media:reencode`

## Po co

Widzowie mają mieć napisy PL/EN (TASK §5 p. 4, ROADMAP S4, Done S5/S9). Redaktor dodaje je w panelu do nagrania; od PR 4 strumień powstaje z zachowanych plików mp4, więc dodanie albo poprawka napisów to ponowne pakowanie (sekundy–minuty), nie kodowanie (godziny). Operator potrzebuje też `vod media:reencode`: przekodowania z zachowanego oryginału (zmiana presetu, drabinki, w przyszłości DRM) bez wyłączania widzom bieżącego nagrania.

## Cele

- Redaktor wgrywa plik napisów (WebVTT, także SRT) dla języka strony (`pl`, `en`: lokale motywu), zastępuje go albo usuwa. Panel pokazuje, które języki są, z liczbą napisów.
- Napisy należą do nagrania (assetu), nie do tytułu: czasy pasują do konkretnego nagrania (decyzja autora). Nowe nagranie zaczyna bez napisów; przycisk „Skopiuj napisy z poprzedniego nagrania” kopiuje wszystkie języki z najnowszego starszego nagrania tytułu, które je ma (decyzja autora).
- Napisy trafiają do strumienia jako osobne ścieżki tekstowe (HLS `SUBTITLES`, DASH `text`), sprawdzane przed publikacją jak reszta strumienia.
- Zmiana napisów gotowego nagrania przepakowuje je w tle; widzowie oglądają dotychczasowy strumień, dopóki nowy nie przejdzie sprawdzenia (podmiana katalogu `stream/` z PR 4).
- `vod media:reencode <slug>` i `vod media:reencode --all`: przekodowanie bieżącego nagrania tytułu (wszystkich tytułów) z oryginału; nagranie gotowe zostaje odtwarzane do końca nowego przetwarzania.

## Poza zakresem

- Wyświetlanie napisów widzom (player, S5). Napisy wypalane w obraz, tłumaczenie automatyczne, edycja napisów w panelu, przesuwanie czasów.
- Inne formaty niż WebVTT i SRT (TTML, ASS).
- Języki spoza lokali motywu.

## Czego nie wolno (anty-cele)

- Zmiana napisów nie może uruchamiać kodowania (godziny CPU).
- Nowe wgranie nie może po cichu przejąć napisów starego (rozjechana synchronizacja bez wiedzy redaktora): kopiowanie tylko na żądanie.
- Zły plik napisów nie może zepsuć gotowego strumienia: odrzucony przy wgraniu (z numerem linii), a gdyby przeszedł, sprawdzenie strumienia nie dopuści publikacji i widzowie zostają przy starym.
- Przepakowanie dla napisów nie może zgubić zmiany zrobionej w trakcie (druga poprawka, gdy pierwsza się pakuje).

## Podejścia

**Przechowywanie napisów**
1. **W bazie (wybrane, decyzja autora PR):** tabela `asset_subtitles`, treść jako tekst (limit 1 MB; 2 h spektaklu to ok. 100–200 KB). Transakcyjnie z resztą stanu, bez sprzątania plików, kopiowanie to `INSERT … SELECT`. Encoder zapisuje pliki `.vtt` do katalogu roboczego przed pakowaniem.
2. Pliki w `storage/subtitles/<asset_id>/<lang>.vtt`. Odrzucone: drugi stan do synchronizacji z bazą i do sweepów, bez korzyści przy tej wielkości.

**`media:reencode`**
1. **Jako nowe nagranie z tego samego oryginału (wybrane, decyzja autora PR):** komenda tworzy twardy link oryginału pod nowym kluczem (`originals/<nowe upload_id>.<ext>`), wstawia nowy asset i kopiuje napisy (ten sam materiał, więc zawsze) w jednej transakcji. Dalej wszystko jak przy wgraniu: kodowanie, pakowanie, `ready`, zastąpienie starego i usunięcie jego plików (usunięcie starego klucza nie rusza danych nowego linku). Encoder bez zmian; nowe są tylko: operacja magazynu `Link(srcKey, dstKey)` (w `os.Root`, z `checkKey`), wariant `Insert` z kopiowaniem napisów w tej samej transakcji (inaczej awaria po commicie wypuściłaby nagranie bez napisów, zastępując to z napisami) i wspólna funkcja sprzątania po `Insert`, wydzielona z `Service.Finish` i użyta przez oba miejsca.
2. Przekodowanie w miejscu (flaga joba „od nowa” na tym samym assecie). Odrzucone: `Publish` podmienia cały `encoded/<id>/` razem z odtwarzanym `stream/`, `MarkEncoded` zdegradowałby `ready` do `encoded`; wymagałoby to wyjątków w trzech miejscach dla tego samego efektu.

## Model

- Migracja 8: tabela `asset_subtitles (asset_id uuid REFERENCES assets ON DELETE CASCADE, lang text, body text NOT NULL, cues int NOT NULL, uploaded_by uuid NULL, updated_at timestamptz, PRIMARY KEY (asset_id, lang))`; `assets.subtitles_rev int NOT NULL DEFAULT 0`, zwiększany przy każdej zmianie napisów assetu (wgranie, zastąpienie, usunięcie, kopiowanie) w tej samej transakcji. Bez backfillu. Kolumna `copied_from uuid NULL` mówi, z którego nagrania napisy skopiowano (przycisk, reencode); własne wgranie ją czyści.
- Zmiana napisów oglądanego nagrania (wgranie, zastąpienie, usunięcie języka) trafia też do nowszych, niezastąpionych nagrań, które mają skopiowane z niego napisy: do języków będących kopią i do języków, których nowsze nie ma, o ile napisy mieszczą się w jego długości. Napisy wgrane dla nowszego nagrania zostają nietknięte. Inaczej poprawka zrobiona w trakcie reencode przepadłaby, gdy nowe nagranie przejmie odtwarzanie (decyzja autora PR, po przeglądzie). Kopia, do której poprawka się nie zmieściła, zostaje bez zmian i jest oznaczona jako starsza (panel to pokazuje). Usunięcie języka usuwa też jego kopię; gdy to była ostatnia skopiowana, nowsze nagranie przestaje być kopią i późniejsze wgranie do oglądanego już do niego nie trafia. Panel oznacza takie kopie, a ostrzeżenie „pending” pojawia się, gdy nowszemu brakuje któregokolwiek języka oglądanego.
- Zmiana napisów na assecie `superseded`: odmowa (`ErrJobState`).
- Co uruchamia pakowanie po zmianie napisów (w tej samej transakcji co zmiana):
  - asset `ready` bez aktywnego joba: job pakowania (`InsertJob`);
  - asset z aktywnym jobem (wgrany, kodowany, pakowany): nic, job weźmie napisy przy pakowaniu;
  - asset `uploaded`/`encoded` po błędzie lub anulowaniu: nic, napisy wejdą przy Ponów.
- Gubienie zmian: encoder czyta napisy z `subtitles_rev` na początku pakowania (`JobStore.Subtitles(ctx, jobID, token) ([]Subtitle, rev int, error)`), a `Ready` dostaje ten `rev`. Gdy w chwili `Ready` rev assetu jest inny (zmiana w trakcie pakowania), `Ready` kończy job jak zwykle i w tej samej transakcji kolejkuje następny job pakowania.
- Job na assecie `ready` (przepakowanie): `Claim` niesie renditions; encoder tylko pakuje; `PublishStream` podmienia `stream/`; `Ready` na assecie już `ready` kończy job `succeeded` bez zmiany stanu, bez zastępowania innych nagrań tytułu (nowsze wgranie w trakcie musi zostać) i bez `AssetReady`; `EncodingCompleted` jak zawsze. Brak plików mp4 na assecie `ready`: job `failed` z `packaging` i szczegółem „brak plików; użyj media:reencode” (bez kodowania od nowa: `Publish` usunąłby odtwarzany strumień).
- Ponów: dozwolone także dla `ready`, gdy ostatni job `failed`/`cancelled` (ponawia przepakowanie). Anuluj przepakowania: jak każdego joba.
- Kolejka (decyzja autora): job przepakowania ma pierwszeństwo przed kodowaniem. `encoding_jobs.kind` (`encode` | `repack`, domyślnie `encode`), `repack` ustawiany, gdy job powstaje dla assetu `ready` (zmiana napisów, Ponów przepakowania, ponowne kolejkowanie w `Ready`). `ClaimJob` bierze najpierw `repack`, potem najstarsze. Trwającego kodowania nie przerywa: przy jednym workerze poprawka czeka najwyżej na jego koniec (godziny, nie dni po `--all`).
- Zdarzenia: bez nowych (nikt ich jeszcze nie potrzebuje; S5 czyta stan).

## Napisy: walidacja (domena, czyste funkcje)

- Plik ≤ 1 MB, UTF-8 (BOM usuwany; inne kodowanie: błąd „zapisz plik jako UTF-8”), końce linii znormalizowane do LF.
- WebVTT: nagłówek `WEBVTT`; SRT rozpoznany po pierwszym bloku (numer, czas z przecinkiem) i zamieniany na WebVTT (przecinek → kropka, nagłówek, numery usunięte).
- Każdy napis: poprawny czas `start --> end` (`hh:mm:ss.mmm` albo `mm:ss.mmm`), `end > start`, tekst niepusty; co najmniej jeden napis. Ustawienia napisu (`align:` itp.) przepuszczane; bloki `NOTE`/`STYLE`/`REGION` przepuszczane.
- Gdy długość nagrania jest znana (`encoded`/`ready`): koniec ostatniego napisu ≤ długość + 1 s; dla nagrania jeszcze nie przetworzonego to samo sprawdza się przy pakowaniu (kod `stream_check`, szczegół: język i czas).
- Błąd: komunikat z numerem linii („Linia 42: niepoprawny czas”), plik nie zapisany. Zapisany jest tekst po normalizacji (WebVTT), liczba napisów do panelu.

## Pakowanie i sprawdzenie

- `PackageInput` dostaje napisy: `[]{Lang string /*pl*/, File string /*ścieżka .vtt w katalogu roboczym*/, Name string /*„Polski”*/}`. Strumień na język: `in=<work>/sub-<lang>.vtt,stream=text,segment_template=<out>/text-<lang>/$Number$.vtt,playlist_name=text-<lang>/index.m3u8,hls_group_id=text,hls_name=<Name>,language=<ISO 639-2>` (spike na v3.9.3: działa, HLS `#EXT-X-MEDIA:TYPE=SUBTITLES`, DASH `AdaptationSet contentType="text"` z `SegmentTimeline`, segmenty `.vtt` po 6 s).
- Ścieżka napisów nie może być domyślnie włączona: w spike'u Shaka oznaczyła ją `DEFAULT=YES` (z `--default_language`). Rozwiązanie sprawdzone na v3.9.3: `--default_text_language zxx` (kod „bez treści językowej”) daje `DEFAULT=NO` dla wszystkich napisów, audio zostaje `DEFAULT=YES`. Ścieżka tekstowa kończy się na granicy segmentu po ostatnim napisie (napisy do 9 s przy 14 s obrazu: 12 s), nie na końcu obrazu.
- `CheckStream` (`StreamWant.Subtitles []string` z językami): w masterze grupa `SUBTITLES` z każdym językiem, każda playlista ma `#EXT-X-ENDLIST`, segmenty istnieją i są niepuste (segment bez napisów to sam nagłówek `WEBVTT`), suma `#EXTINF` ≥ koniec ostatniego napisu i ≤ długość obrazu + jeden segment (spike: tekst kończy się pełnym segmentem po końcu obrazu); w MPD reprezentacja `text` na język z liczbą segmentów jak w HLS. Bez FFprobe dla tekstu. Brak napisów: zero ścieżek tekstowych, jak dziś.
- Spike'owy master pokazał też, że wariant wideo dostaje `SUBTITLES="text"`; brak napisów = brak atrybutu.

## Panel (sekcja „Nagranie”)

- Które nagranie (decyzja autora): napisy dotyczą najnowszego nagrania (redaktor przygotowuje je, zanim wejdzie na antenę). Gdy najnowsze jest jeszcze przetwarzane, a widzowie oglądają starsze (`ready`), panel pokazuje dodatkowo podsekcję „Napisy oglądanego nagrania” z tymi samymi akcjami dla nagrania odtwarzanego (poprawka literówki bez czekania); znika, gdy nowe zastąpi stare. Trasy napisów działają więc na konkretnym nagraniu (`asset_id` w formularzu), a serwis sprawdza, że to najnowsze albo odtwarzane nagranie tego tytułu.
- Ostrzeżenie: gdy nagranie odtwarzane nie ma napisów, a najnowsze starsze nagranie tytułu je ma (ta sama reguła co przy przycisku kopiowania), panel pokazuje wyraźny komunikat „Nowe nagranie nie ma napisów, poprzednie miało” z przyciskiem „Skopiuj napisy z poprzedniego nagrania”. Ten sam komunikat (w trybie przyszłym) przy przetwarzanym nagraniu bez napisów, gdy odtwarzane je ma.
- Podsekcja „Napisy”: lista języków nagrania (nazwa języka, liczba napisów, data, „Zastąp”, „Usuń”), formularz: wybór języka, plik `.vtt`/`.srt`, „Wgraj napisy” (zwykły formularz multipart, bez JS; redirect na stronę tytułu z komunikatem albo błędem z numerem linii). Dla nagrania `superseded` (nie ma go w panelu) nie dotyczy.
- „Skopiuj napisy z poprzedniego nagrania”: widoczny, gdy bieżące nagranie nie ma napisów, a starsze nagranie tytułu je ma; pod przyciskiem zdanie „Sprawdź synchronizację, jeśli nagranie się zmieniło”.
- Nagranie `ready` z aktywnym jobem (przepakowanie): status gotowy jak dziś plus zdanie „Aktualizowanie strumienia (napisy)…” i odświeżanie jak przy przetwarzaniu. Błąd przepakowania: gotowy plus „Nie udało się zaktualizować strumienia; widzowie oglądają poprzednią wersję” ze szczegółem i Ponów.
- Uprawnienia: jak reszta sekcji (admin), formularze z `SameOrigin`.

## `vod media:reencode`

- Twardy link dzieli czas modyfikacji ze źródłem, więc `SweepOriginals` uznałby nowy klucz za starszy niż `OrphanAge` i mógłby go usunąć przed commitem `Insert`. Dlatego zaraz po utworzeniu linku komenda ustawia mu bieżący czas (`Chtimes`; to ten sam i-węzeł co źródło, co nie szkodzi: źródło jest znanym kluczem i sweep go nie rusza).
- Źródło (decyzja autora PR): nagranie odtwarzane (`ready`), nie najnowsze. Po nieudanym nowszym wgraniu najnowsze to zepsuty plik, a widzowie oglądają starsze; przekodowanie ma zmienić to, co oglądają. Gdy nowsze nagranie jest w trakcie przetwarzania (aktywny job), tytuł jest pomijany z komunikatem (reencode nie anuluje cudzego wgrania). Tytuł bez nagrania `ready`: pominięty z komunikatem. Nowsze nagranie po błędzie lub anulowaniu zostaje zastąpione przez `Insert`, jak przy wgraniu.
- `vod media:reencode <slug>`: nagranie odtwarzane → nowy asset z tym samym oryginałem (twardy link pod nowym kluczem; inny system plików niż oryginał nie wchodzi w grę, bo to ten sam katalog `originals/`), `original_name` i rozmiar jak w źródle, `uploaded_by` puste, napisy skopiowane, `AssetUploaded` jak zwykle. Wypisuje id nowego assetu i tytuł.
- `--all`: to samo dla każdego tytułu z nagraniem odtwarzanym, kolejno; pominięcia z komunikatem, kod wyjścia 0, jeśli nie było błędów.
- Brak pliku oryginału: błąd dla tego tytułu (z `--all`: dalej z następnymi, kod wyjścia ≠ 0 na końcu).
- Wymaga `storage_dir` (jak `serve`); w compose: `docker compose run --rm vod media:reencode <slug>`.

## Wdrożenie

- Migracja 8 bez backfillu, kolejność dowolna (stary encoder nie dotyka napisów). Dokumentacja: `deploy/README.md` (napisy, `media:reencode`), ROADMAP §S4 (PR 5, koniec S4).

## Ograniczenia

- Go 1.26, hexagonal: parsowanie i normalizacja napisów oraz argumenty packagera w domenie, bez I/O; aplikacja orkiestruje; adaptery: Postgres, pliki, HTTP.
- Każda zmiana testami najpierw; test z prawdziwym packagerem dla napisów (pomijany bez binarki), test wyścigu „zmiana napisów w trakcie pakowania” na Postgresie.

## Dla wykonawcy

- Nazwy języków do `hls_name` (z lokali motywu albo stała mapa pl → „Polski”, en → „English”).
- Układ podsekcji w szablonie, teksty pl/en.
