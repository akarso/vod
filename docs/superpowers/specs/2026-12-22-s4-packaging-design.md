# S4 PR 4: packaging (projekt)

Data: 2026-12-22. Poprzedni krok: PR 3 (encoding), `docs/superpowers/specs/2026-12-22-s4-encoding-design.md`. Wnioski i komendy: `docs/spikes/2026-12-22-s0-encoding.md` (punkty 8–9) i `docs/spikes/s0-package.sh`.

## Po co

Po PR 3 nagranie kończy jako zestaw plików mp4 (szczeble jakości + audio) i miniatura. Odtwarzacz (S5, Shaka Player) potrzebuje strumienia adaptacyjnego: manifestów HLS i DASH oraz segmentów. Ten PR robi z wyniku encodingu strumień gotowy do odtwarzania, sprawdza go i wprowadza stan `ready` (zdarzenie `AssetReady`), na który czeka S5. Domyka też decyzję użytkownika „wariant B”: gotowe nagranie zostaje odtwarzalne, dopóki nowe nie będzie gotowe.

## Cele

- Każde zakodowane nagranie dostaje strumień: CMAF (fMP4), segmenty 6 s, manifest HLS (`master.m3u8`) i DASH (`manifest.mpd`) z jednego zestawu segmentów; audio z językiem `pl` (z `audio_lang`, jak w PR 3) i jako domyślne.
- Strumień jest sprawdzany przed uznaniem nagrania za gotowe (sekcja „Walidacja”).
- Stan `ready` i zdarzenie `AssetReady`. Przełączenie (wariant B): nowe nagranie zastępuje gotowe dopiero, gdy samo jest gotowe.
- Panel: „Gotowe do odtwarzania” (czas, jakości, miniatura) i, w trakcie przetwarzania nowego, informacja, że widzowie nadal dostają poprzednie gotowe nagranie.
- Nagrania już zakodowane w PR 3 (stan `encoded`) dostają strumień po wdrożeniu bez ponownego kodowania.

## Poza zakresem (z decyzji użytkownika: wariant A podziału)

- Napisy WebVTT (wgrywanie w panelu, pakowanie do manifestów) i `media:reencode`: PR 5.
- Wydawanie strumienia widzom (nginx, tokeny na manifesty i segmenty): S5. W tym PR strumień leży w `storage/encoded/<asset_id>/stream/`, nikt go nie serwuje.
- DRM (TASK: tylko przygotowanie; pakowanie bez szyfrowania).

## Anty-cele

- Ponowne kodowanie (godziny CPU), gdy zawiodło tylko pakowanie albo jego sprawdzenie.
- Chwila, w której tytuł z gotowym nagraniem nie ma żadnego gotowego nagrania (przy wymianie, przy błędzie nowego, przy anulowaniu nowego).
- Strumień uznany za gotowy, choć brakuje w nim segmentu albo manifest go nie opisuje.

## Podejścia

1. **Shaka Packager jako drugi krok tego samego joba, z `encoded` jako trwałym punktem kontrolnym (wybrane).** Job po encodingu publikuje pliki mp4 i oznacza asset `encoded` (commit), potem pakuje, sprawdza i oznacza `ready`. Job, który zastanie asset `encoded` (ponowienie po błędzie pakowania, przerwanie, nagrania z PR 3), tylko pakuje. Shaka Packager sprawdzony w spike'u (4,3 s na film, odtwarzanie HLS i DASH bez błędów).
2. Muxery HLS/DASH samego FFmpeg. Odrzucone: bez drugiej binarki, ale niesprawdzone w spike'u, a wspólne segmenty dla HLS i DASH z osobną grupą audio są w FFmpeg kruche (atrybuty `CODECS`, grupy audio).
3. Osobny rodzaj joba / kolejka pakowania. Odrzucone: więcej schematu dla tego samego efektu, który daje punkt kontrolny w stanie assetu.

Wybór podejścia i reszty „jak” to decyzje autora projektu (użytkownik zostawił „jak”, jak w PR 3).

## Przebieg joba

1. Claim jak w PR 3.
2. Asset `uploaded`: encoding jak w PR 3, potem `Publish` plików mp4 i miniatury do `storage/encoded/<asset_id>/` i zapis `encoded` (renditions, probe) **bez kończenia joba** (job dalej `running`, ta sama dzierżawa).
3. Asset `encoded` (od razu albo po kroku 2): pakowanie do katalogu roboczego joba (`storage/work/<job_id>-<token>/stream/`), walidacja, potwierdzenie dzierżawy (jak przed `Publish` w PR 3), przeniesienie do `storage/encoded/<asset_id>/stream/` (zastąpienie istniejącego katalogu: stary odsunięty, nowy na miejsce, stary usunięty), zapis `ready` + zakończenie joba `succeeded` w jednej transakcji.
4. W tej samej transakcji co `ready`: pozostałe niezastąpione nagrania tytułu (w praktyce poprzednie `ready`) przechodzą w `superseded`; zdarzenie `AssetReady` (`asset_id`, `title_id`, `replaced_asset_id` albo null). Po commicie encoder usuwa pliki zastąpionego (oryginał i `encoded/<id>/`); co się nie uda, sprząta sweep w `serve`. Sweep oryginałów dziś pomija klucz, który nazywa jakikolwiek wiersz assetu, także zastąpionego, więc nieudane usunięcie oryginału zostaje na zawsze (tak samo w `Finish` z PR 3): w tym PR sweep usuwa też oryginały assetów `superseded` (decyzja autora, po uwadze recenzenta). Usuwanie od razu jest bezpieczne, bo w tym PR nikt nie serwuje strumienia; S5 (serwowanie) musi rozważyć opóźnienie usunięcia, żeby widz w trakcie seansu starego nagrania nie stracił segmentów (notatka do ROADMAP §S5).
5. Asset `superseded` w chwili zapisu (nowsze wgranie w międzyczasie): job `cancelled`, wynik usunięty, jak w PR 3.

Postęp: encoding zajmuje 0–0,98 (jak dziś, przeskalowane), pakowanie i walidacja ustawiają 0,99. Pakowanie trwa sekundy, więc bez osobnego paska; watchdog „bez postępu” z PR 3 obejmuje też pakowanie (`touch` przed krokiem).

Pliki mp4 szczebli **zostają** po pakowaniu (decyzja autora): PR 5 (napisy) przepakowuje strumień przy każdej zmianie napisów, a pakowanie potrzebuje mp4. Koszt: ok. 8,6 GB na 2 h spektaklu (spike, punkt 7) obok segmentów tej samej wielkości. Bez nich każda zmiana napisów to ponowny encoding.

## Model

- `assets.state` dostaje `ready`. Stany: `uploaded` → `encoded` → `ready`; `superseded` z każdego.
- `SupersedeOthers` przy nowym wgraniu pomija `ready` (warunek jest od PR 3) i `superseded`. Nowe wgranie nad gotowym: gotowe zostaje, nowe idzie do kolejki. Nowe wgranie nad nowym w trakcie: to w trakcie zastąpione i anulowane, gotowe zostaje.
- Przy zapisie `ready`: zastąpione zostają wszystkie inne niezastąpione nagrania tytułu.
- Tytuł ma najwyżej jedno `ready` (indeks częściowy unikalny `(title_id) WHERE state = 'ready'`; wymiana w jednej transakcji, kolejność blokad: najpierw assety tytułu, potem job, jak w PR 3).
- „Bieżące” nagranie panelu (`Current`) bez zmian: najnowsze niezastąpione. Nowe: „odtwarzane” = `ready` tytułu (`Playing`), w praktyce różne od bieżącego tylko w trakcie przetwarzania nowego.
- Ponów (panel) jest dziś dozwolone tylko dla assetu `uploaded`; rozszerzone na `encoded` (ponawia samo pakowanie).
- Kody błędów: `packaging` (Shaka Packager zakończył się błędem; ponawialny), `stream_check` (walidacja nie przeszła; ponawialny). Ponowienie po nich tylko pakuje.
- Migracja: `ready` w CHECK, indeks unikalny, kolejka: job `queued` dla każdego assetu `encoded` (najnowszego niezastąpionego tytułu) bez aktywnego joba. W dół: `ready` → `encoded`, usunięcie indeksu.

## Pakowanie

- Shaka Packager z flagami ze spike'u: `--segment_duration 6 --default_language <lang> --generate_static_live_mpd`, `--hls_master_playlist_output master.m3u8 --mpd_output manifest.mpd`; strumień na szczebel `in=v<N>.mp4,stream=video,init_segment=v<N>/init.mp4,segment_template=v<N>/$Number$.m4s,playlist_name=v<N>/index.m3u8`; audio `in=audio.mp4,stream=audio,...,hls_group_id=audio,hls_name=main,language=<lang>`. Bez audio: bez strumienia audio.
- Język: wartość z `audio_lang` (ISO 639-2, `pol`), ta sama co w metadanych audio; Shaka przyjmuje kody 639-2 i zapisuje w manifestach.
- Job, który tylko pakuje (asset `encoded`), nie ma probe w pamięci: długości obrazu i audio do walidacji czyta FFprobe z plików mp4 w `encoded/<id>/`.
- Pakowanie pisze do świeżego `stream/` w katalogu roboczym (po kroku 2 katalog roboczy został przeniesiony przez `Publish`, więc encoder zakłada nowy).
- Uruchamiany jak FFmpeg w PR 3: niski priorytet, ginie z encoderem, anulowanie SIGTERM, ogon stderr do szczegółu błędu.
- Port `Tools` dostaje `Package(ctx, in PackageInput) (tail string, err error)`; argumenty buduje domena (`PackageArgs`), jak `EncodeArgs`.
- Dystrybucja: binarka statyczna `packager-linux-x64` z wydań GitHub `shaka-project/shaka-packager` w wersji ze spike'u (v3.9.3), z przypiętą sumą SHA-256: w obrazie `encoder` (Dockerfile), w CI (krok obok FFmpeg), w systemd instrukcja w `deploy/README.md`. Klucz konfiguracji `encoder_packager` (`VOD_ENCODER_PACKAGER`, domyślnie `packager`), sprawdzany przy starcie encodera i w `doctor`, jak FFmpeg.

## Walidacja strumienia

Przed `ready`, na katalogu roboczym:

- `master.m3u8` parsuje się; każdy wariant (`#EXT-X-STREAM-INF`) i grupa audio (`#EXT-X-MEDIA`) wskazuje istniejącą playlistę; liczba wariantów = liczba szczebli; audio jest, gdy źródło ma audio.
- Każda playlista mediów: `#EXT-X-MAP` (init) istnieje; każdy `#EXTINF` wskazuje istniejący, niepusty segment; suma `#EXTINF` = długość obrazu ±1 s (audio: długość audio ±1 s); `#EXT-X-ENDLIST` jest.
- `manifest.mpd` parsuje się (XML); jeden `Representation` na szczebel (szerokość i wysokość jak w renditions) plus audio; `SegmentTemplate`/`SegmentTimeline` daje te same segmenty, co pliki na dysku (wspólne z HLS).
- `ffprobe` na init + pierwszym i ostatnim segmencie każdego strumienia (sklejonych): czyta się, kodek i wymiary zgodne.
- Błąd: job `failed` z `stream_check` i szczegółem (który plik, co nie tak).

## Panel

- `ready`: „Gotowe do odtwarzania” z czasem, jakościami i miniaturą (jak `encoded` dziś).
- `encoded` z aktywnym jobem: jak „przetwarzanie” (postęp 99%, „pakowanie”).
- Bieżące nagranie różne od odtwarzanego (nowe w trakcie, po błędzie albo anulowaniu): pod statusem nowego zdanie „Widzowie oglądają poprzednie nagranie (wgrane <data>)”, bez miniatury.
- Polling jak w PR 3; JSON bez zmian (status `ready` dochodzi, `final` gdy gotowe).

## Zdarzenia

- `AssetReady` `{asset_id, title_id, replaced_asset_id}` przez outbox w transakcji zapisu `ready`. `EncodingCompleted` zostaje (emitowane przy `ready`, jak dziś przy końcu joba); `AssetEncoded` nie wprowadzamy (nikt go nie potrzebuje).

## Ograniczenia

- Go 1.26, hexagonal: domena bez I/O (argumenty, parsowanie manifestów jako czyste funkcje na treści), aplikacja orkiestruje, adaptery wołają binarki i dysk.
- Każda zmiana testami najpierw; testy z prawdziwym Shaka Packagerem pomijane, gdy brak binarki (jak FFmpeg), w CI binarka jest.
- Dokumentacja: `deploy/README.md`, `deploy/config.example.yaml`, ROADMAP §S4 (i notatka do §S5 o opóźnionym usuwaniu).
- Wdrożenie: zatrzymać encoder przed `migrate` (encoder z PR 3 wziąłby jobs z migracji i kodował od nowa), potem wdrożyć nowy obraz encodera; zapisane w `deploy/README.md`.

## Co zostaje budowniczemu

- Dokładny podział na zadania, nazwy zapytań sqlc, układ pakietów w adapterze.
- Czy parser HLS/MPD to jeden plik domeny czy dwa.
- Teksty panelu (pl/en) w stylu istniejących.
