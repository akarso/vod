# S5 — Odtwarzanie darmowego tytułu (projekt)

## Po co

Bramka G1: pierwszy film od wgrania do odtworzenia. Zalogowany widz ogląda tytuł oznaczony jako darmowy i wznawia od miejsca przerwania. Pliki strumienia są dostępne tylko z ważnym, krótkotrwałym tokenem; nie ma publicznego URL do nagrań.

## Cele, poza zakresem, czego unikać

- Cele: token na manifestach i segmentach sprawdzany w nginx; podgląd nagrania dla redakcji; przełącznik „darmowy dla zalogowanych” na tytule (decyzja autora: wariant A); prawo do oglądania (entitlement) ze źródłem `free_offer`; strona odtwarzacza w motywie z napisami i watermarkiem (e-mail widza); sesja odtwarzania z pozycją wznowienia; zastąpione nagranie nie znika widzowi w trakcie seansu.
- Poza zakresem: wypożyczenia i wygasanie (S6), zakup (S7), kody (S8), Chromecast i AirPlay (S9), DRM, nadawanie dostępu pojedynczym widzom przez redakcję (źródło `admin` zostaje w modelu, bez panelu).
- Czego unikać: ruch do aplikacji przy każdym segmencie; token, który przeżywa seans o dni; ścieżka, przez którą nginx mógłby wydać oryginał albo pliki robocze; nginx, który przy złej konfiguracji przepuszcza zamiast odmawiać; wiązanie tokenu z ciasteczkiem (zablokowałoby Cast w S9).

## Podejścia do tokenu (ADR-004)

1. **nginx `secure_link`, token i sesja w ścieżce (wybrane, decyzja autora PR):** URL `/stream/<expires>/<sig>/<sid>/<asset_id>/<plik>`; podpis obejmuje termin, id sesji i id nagrania, więc jeden token działa na wszystkie pliki jednego nagrania w jednej sesji, a względne adresy w playlistach dziedziczą prefiks bez przepisywania manifestów. nginx sprawdza podpis sam, bez aplikacji, i zapisuje `sid` w logu dostępu, więc wyciek linku da się przypisać do sesji (a przez nią do konta). Nie wymaga ciasteczka: odbiornik Cast po prostu pobiera adresy.
2. `auth_request` do aplikacji z ciasteczkiem: najprostsze cofanie dostępu, ale żądanie do Go przy każdym segmencie i ciasteczko nie przejdzie na Chromecast.
3. `secure_link` z tokenem w query: względne adresy w playlistach gubią query; trzeba by przepisywać manifesty albo każde żądanie w odtwarzaczu.
4. `secure_link` bez sesji (pierwsza wersja tego projektu): prostsze, ale przekazany link nie wskazuje nikogo; watermark w stronie nie pomaga, bo link zagra w VLC bez strony.

Konsekwencje 1: `secure_link_md5` to MD5 z sekretem (jedyna funkcja modułu); przy terminie 10 min i sekrecie z 32 losowych bajtów akceptowalne. Przekazany link działa do terminu; „cudzy token” z kryteriów S5 to token innego nagrania lub sesji → 403.

## Odnawianie (wspólne dla podglądu i widza)

- Odtwarzacz to Shaka Player 4.16.6 z UI (zvendorowany, Apache-2.0, bez npm), zawsze przez MSE. Przeglądarki bez MSE/ManagedMediaSource (iOS < 17.1) dostają komunikat „zaktualizuj przeglądarkę” zamiast odtwarzania natywnego, bo natywny `src=` omija filtr żądań i stanąłby po 10 min (decyzja autora PR). AirPlay i Cast: S9.
- Odnowienie jest przypięte do sesji i nagrania: żądanie niesie `sid` i `asset`, serwer sprawdza, że sesja należy do pytającego, nagranie do tytułu i ma pliki (gotowe albo zastąpione w okresie łaski), i podpisuje ten sam `sid`/`asset` z nowym terminem. Nigdy nie przełącza na nowsze nagranie w trakcie seansu.
- Filtr żądań Shaki jest asynchroniczny: przed każdym żądaniem, gdy do terminu zostało mniej niż połowa (5 min), czeka na odnowienie (jedno naraz) i podmienia prefiks. Działa też po uśpieniu karty: pierwsze żądanie po wybudzeniu najpierw odnawia.
- nginx odpowiada na przeterminowany token **410** (zły podpis: 403). Shaka traktuje 401/403 jako błąd krytyczny bez ponowień, a 410 jako błąd do ponowienia; przy ponowieniu filtr już odnawia. Do sprawdzenia testem w PR 1.
- Endpointy tokenu odpowiadają JSON-em z `Cache-Control: no-store`; brak logowania → 401 JSON (nie przekierowanie), odtwarzacz pokazuje „zaloguj się ponownie”.

## Sekret

- `stream_secret` (env `VOD_STREAM_SECRET`): dokładnie znaki `[A-Za-z0-9_-]`, co najmniej 43 (32 losowe bajty w base64url); inne znaki psułyby cudzysłowy i zmienne w konfiguracji nginx. Wymagany przez `serve` przy ustawionym `storage_dir`; `encoder`, `worker` i komendy go nie potrzebują. `vod doctor` sprawdza format. README podaje polecenie generujące.
- nginx: `vod.conf` włącza `/etc/nginx/conf.d/vod-stream-secret.inc` (`set $vod_stream_secret "…";`) i przed `secure_link` odmawia (403), gdy sekret jest pusty: zła konfiguracja odmawia zamiast przepuszczać. Docker Compose: szablon w `deploy/nginx/templates/` wypełniany przez obraz nginx z `VOD_STREAM_SECRET`, w compose `${VOD_STREAM_SECRET:?…}`, więc brak zmiennej zatrzymuje start. systemd: operator zapisuje plik z tej samej wartości; bez pliku nginx nie wstaje (README to mówi; plik jest potrzebny zawsze, także bez nagrań).
- Zmiana sekretu unieważnia wszystkie linki naraz: trwające seanse kończą się błędem, widz odświeża stronę. README opisuje zmianę jako operację w ciszy (decyzja autora PR).
- Wykrywanie niezgodności: `serve` przy starcie zapisuje mały plik kontrolny (`encoded/00000000-0000-0000-0000-000000000000/stream/check.m3u8`), a `vod doctor` pobiera go przez `base_url` podpisanym linkiem; 403/404 daje nazwany błąd („nginx i aplikacja mają różne sekrety” / „nginx nie widzi plików nagrań”) zamiast cichego „każdy strumień 403”.

## Uprawnienia do plików

Aplikacja tworzy katalogi `0750` i pliki prywatne; nginx działa jako inny użytkownik. Decyzja autora PR: wspólna grupa, pliki strumienia czytelne dla grupy.
- Katalogi `encoded/…` `0750`, pliki strumienia (w tym `.vtt` napisów) `0640`; oryginały i pliki robocze bez zmian (nginx ich nie serwuje).
- Docker: kontenery `vod` działają jako `65532:101` (101 to grupa `nginx` w obrazie nginx), więc pliki mają grupę, którą mają procesy robocze nginx.
- systemd: użytkownik nginx (`www-data`) w grupie `vod`; README.
- Test kontrolny z `vod doctor` (wyżej) wykrywa też brak uprawnień.

## Podział na PR-y

1. **Dostarczanie strumienia i podgląd w panelu** (szczegóły niżej).
2. **Opóźnione usuwanie zastąpionych nagrań:** kolumna `superseded_at`; pliki zastąpionego znikają po okresie łaski (config, domyślnie 6 h), w obu miejscach, które dziś usuwają (zaraz po zastąpieniu i sweep zastąpionych), trwale (po restarcie też, z `superseded_at`). Do końca okresu odnowienie dla sesji starego nagrania działa (przypięcie do `asset` z PR 1). Kontrola wolnego miejsca liczy zakodowane pliki w okresie łaski. Musi wejść przed PR 3.
3. **Darmowy tytuł dla widza:** przełącznik w formularzu tytułu, entitlement (`free_offer`, bez terminu; termin to S6), przycisk „Oglądaj” (niezalogowany → logowanie i powrót), strona odtwarzacza w motywie (Shaka UI, napisy, watermark z e-mailem widza jako odstraszacz przy nagrywaniu ekranu), token tylko z ważnym entitlementem i dla opublikowanego tytułu z gotowym nagraniem; `sid` to sesja widza (PR 3: losowa na otwarcie odtwarzacza, zapisana z kontem; PR 4 zastępuje ją `PlaybackSession`).
4. **Sesja odtwarzania:** `PlaybackSession` (jej id jako `sid`), heartbeat z pozycją co 30 s, wznowienie, `PlaybackSessionStarted` (pod S6), skróty klawiszowe.

Wycofanie publikacji albo usunięcie tytułu: nowe tokeny nie są wydawane, wydane działają do terminu (≤ 10 min), pliki zostają (decyzja autora PR).

## PR 1 — dostarczanie strumienia i podgląd

- **Port `MediaURLSigner`** (media): `Sign(sid, assetID string, now time.Time) (StreamURL, error)`, `StreamURL{Base string; Expires time.Time}`, `Base` = `/stream/<expires>/<sig>/<sid>/<asset_id>/`. `sid`: 22 znaki base64url (16 losowych bajtów). Implementacja `securelink`: `sig` = base64url bez paddingu z MD5 z `"<expires><sid><asset_id> <secret>"` (`secure_link_md5 "$secure_link_expires$sid$asset $vod_stream_secret"`). Termin 10 min.
- **nginx:** `location ~ "^/stream/(?<exp>[0-9]+)/(?<sig>[A-Za-z0-9_-]{22})/(?<sid>[A-Za-z0-9_-]{22})/(?<asset>[0-9a-f-]{36})/(?<file>stream/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+\.(?:m3u8|mpd|mp4|m4s|vtt))$"` (bez `..` i `//` z samej budowy wzorca). Pusty sekret → 403; zły podpis → 403; przeterminowany → 410. `alias` na `encoded/$asset/$file`, `disable_symlinks on from=<katalog encoded>`; `m3u8`/`mpd`/`vtt` z `Cache-Control: no-cache`, `m4s`/`mp4` z `private, max-age=86400`; typy MIME HLS/DASH; `sid` w formacie logu. Poza `stream/` (rungi mp4, `stream.old-N`, `originals/`) nic nie jest osiągalne. Kontener nginx montuje `storage/encoded` tylko do odczytu.
- **Token dla redakcji:** `GET /admin/titles/{id}/recording/stream` → nowa sesja podglądu (losowy `sid`) dla nagrania oglądanego; `GET …/recording/stream?sid=…&asset=…` → odnowienie tej sesji (sid podglądu podpisany HMAC-em z id redaktora, żeby nie trzymać ich w bazie; zastąpione w okresie łaski od PR 2). JSON `{"sid","asset","base","expires","hls":"master.m3u8","dash":"manifest.mpd"}`; brak gotowego nagrania → 404; bez logowania → 401.
- **Podgląd w panelu:** przy gotowym nagraniu przycisk „Podgląd” rozwija odtwarzacz z wyborem napisów; odnawianie jak wyżej. Gdy strumień nie odpowiada (np. `vod serve` bez nginx przy pracy lokalnej), podgląd pokazuje komunikat zamiast pustego odtwarzacza; README dla deweloperów to opisuje.
- **Podmiana `stream/` przy repacku:** zostaje jak w S4 (zamiana katalogów, chwilowe 404, Shaka ponawia 404). PR 1 sprawdza testem dwie rzeczy, na których to stoi: dwa pakowania tego samego materiału dają te same nazwy i bajty segmentów obrazu i dźwięku, a odtwarzacz przeżywa 404 segmentu (ponowienie). Jeśli któreś nie wyjdzie, wersjonowane katalogi strumienia wchodzą do S5 jako osobny PR. Nowy język napisów pojawia się widzowi po przeładowaniu strony.
- **Testy:**
  - podpis zgodny z nginx (prawdziwy nginx z konfiguracji wdrożenia): poprawny token → 200 dla playlisty i segmentu; brak tokenu, zły podpis, token innego nagrania, token innej sesji → 403; przeterminowany → 410; pusty sekret → 403 także z „poprawnym” podpisem; rung mp4, `stream.old-1/`, `originals/` z poprawnym tokenem → 403/404;
  - sekret: niedozwolone znaki i za krótki odrzucane przez config i `vod doctor`; brak w `serve` z `storage_dir` → odmowa startu;
  - endpoint: bez logowania → 401 JSON; odnowienie po tym, jak nowsze nagranie stało się oglądanym, zwraca stare `asset`; cudzy `sid` → 403; `no-store`;
  - `vod doctor`: plik kontrolny przez nginx z innym sekretem → nazwany błąd;
  - pakowanie dwa razy → identyczne segmenty; e2e (chromedp, prawdziwy nginx przed `vod serve`, katalog `encoded/` zamontowany, sekret wygenerowany w teście): podgląd odtwarza fixture z S4 (`playing`), przeżywa wymuszone wygaśnięcie (krótki termin w teście → 410 → odnowienie) i 404 jednego segmentu.

## Co zostaje wykonawcy

Nazwy pakietów i plików, wygląd przycisku podglądu, dodatkowe pola JSON-a, szczegóły MIME i formatu logu w granicach powyżej.
