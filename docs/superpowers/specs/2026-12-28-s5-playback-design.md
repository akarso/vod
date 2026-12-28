# S5 — Odtwarzanie darmowego tytułu (projekt)

## Po co

Bramka G1: pierwszy film od wgrania do odtworzenia. Zalogowany widz ogląda tytuł oznaczony jako darmowy i wznawia od miejsca przerwania. Pliki strumienia są dostępne tylko z ważnym, krótkotrwałym tokenem; nie ma publicznego URL do nagrań.

## Cele, poza zakresem, czego unikać

- Cele: token na manifestach i segmentach sprawdzany w nginx; podgląd nagrania dla redakcji; przełącznik „darmowy dla zalogowanych” na tytule (decyzja autora: wariant A); prawo do oglądania (entitlement) ze źródłem `free_offer`; strona odtwarzacza w motywie z napisami i watermarkiem (e-mail widza); sesja odtwarzania z pozycją wznowienia; ani zastąpione nagranie, ani zmiana napisów nie przerywa widzowi seansu.
- Poza zakresem: wypożyczenia i wygasanie (S6), zakup (S7), kody (S8), Chromecast i AirPlay (S9), DRM, nadawanie dostępu pojedynczym widzom przez redakcję (źródło `admin` zostaje w modelu, bez panelu).
- Czego unikać: ruch do aplikacji przy każdym segmencie; token, który przeżywa seans o dni albo utratę prawa do oglądania o więcej niż jeden termin; ścieżka, przez którą nginx mógłby wydać oryginał albo pliki robocze; nginx, który przy złej konfiguracji przepuszcza zamiast odmawiać; wiązanie tokenu z ciasteczkiem (zablokowałoby Cast w S9).

## Podejścia do tokenu (ADR-004)

1. **nginx `secure_link`, token i sesja w ścieżce (wybrane, decyzja autora PR):** URL `/stream/<expires>/<sig>/<sid>/<asset_id>/<katalog>/<plik>`; podpis obejmuje termin, id sesji i id nagrania. Jeden token działa na wszystkie pliki jednego nagrania w jednej sesji, względne adresy w playlistach dziedziczą prefiks bez przepisywania manifestów, nginx sprawdza podpis bez aplikacji i zapisuje `sid` w logu, więc wyciek da się przypisać do sesji, a przez nią do konta. Bez ciasteczka: odbiornik Cast po prostu pobiera adresy.
2. `auth_request` z ciasteczkiem: żądanie do Go przy każdym segmencie, ciasteczko nie przejdzie na Chromecast.
3. `secure_link` z tokenem w query: względne adresy w playlistach gubią query.
4. `secure_link` bez sesji: przekazany link nie wskazuje nikogo (watermark nie pomaga, link zagra w VLC bez strony).

Konsekwencje 1: `secure_link_md5` to MD5 z sekretem (jedyna funkcja modułu); przy terminie 10 min i sekrecie z 32 losowych bajtów akceptowalne. Przekazany link działa do terminu; „cudzy token” z kryteriów S5 to token innego nagrania lub sesji → 403. Napis podpisywany `"<expires><sid><asset_id> <secret>"` jest jednoznaczny tylko dlatego, że `sid` (22 znaki) i `asset_id` (36) mają stałą długość, wymuszaną wzorcem nginx; tych długości nie wolno luzować.

## Sesje odtwarzania

Jedna tabela `playback_sessions` od PR 1 (decyzja autora PR): `id` (= `sid`, 22 znaki base64url z 16 losowych bajtów), `kind` (`preview` | `viewer`), `account_id` (redaktor albo widz), `title_id`, `asset_id`, `created_at`. PR 4 dodaje pozycję, heartbeat i zdarzenie. Sesja wskazuje konto, więc `sid` w logu nginx identyfikuje osobę.

Przechowywanie: sesje bez limitu do decyzji klienta (potrzebne w S6 i S10; zasady danych osobowych to track Z); logi nginx bez podpisu, rotowane po 14 dniach (README).

## Wydawanie i odnawianie

- **Każde odnowienie sprawdza to samo co wydanie** (decyzja autora PR, po przeglądzie): podgląd — konto nadal jest redaktorem; widz — tytuł opublikowany i ważne prawo do oglądania. Pomija tylko „czy to bieżące nagranie”: odnowienie jest przypięte do `sid` i jego `asset_id` (z sesji, nie z żądania) i nigdy nie przełącza na nowsze nagranie. Nagranie musi mieć pliki: gotowe albo zastąpione w okresie łaski (PR 2). Utrata prawa działa więc najpóźniej po jednym terminie (≤ 10 min), także w środku seansu (pod S6).
- Odpowiedź JSON z `Cache-Control: no-store`: `{"sid","asset","base","ttl_s","hls","dash"}`; `base` = `/stream/<expires>/<sig>/<sid>/<asset_id>/<katalog>/`. Termin podawany jako pozostały czas `ttl_s`, nie zegar.
- Błędy odnowienia mają klasy, które odtwarzacz pokazuje: 401 „zaloguj się ponownie”; 403 „brak dostępu” (cofnięte prawo, cudza sesja); 404 „nagranie nie jest już dostępne, odśwież stronę” (np. koniec okresu łaski, gdy ktoś pauzował przez noc; świadomie przyjęte); 5xx i sieć „problem z połączeniem” (ponowienie z odstępem). Nigdy kręcące się kółko bez końca.

## Odtwarzacz i odnawianie w przeglądarce

- Shaka Player 4.16.6 z UI, zvendorowany (Apache-2.0, bez npm), z `streaming.preferNativeHls: false`; po `load()` sprawdzenie `getLoadMode()` == `MEDIA_SOURCE`, inaczej komunikat „zaktualizuj przeglądarkę” (iOS < 17.1 i każde inne odtwarzanie natywne omijałoby odnawianie). AirPlay i Cast: S9.
- **Odnawianie w pluginie schematu, nie w filtrze żądań** (decyzja po przeglądzie, sprawdzone w źródle 4.16.6: `NetworkingEngine` stosuje filtry żądań raz, a ponowienia wysyłają to samo żądanie; plugin schematu jest wołany przy każdej próbie z bieżącym URI). Plugin owija `HttpFetchPlugin` dla `https`/`http`: przed wysłaniem, jeśli adres zaczyna się od `/stream/`, podmienia prefiks na aktualny, a gdy do terminu zostało mniej niż połowa, najpierw czeka na odnowienie (jedno naraz).
- Termin liczony zegarem monotonicznym przeglądarki: `performance.now()` w chwili odpowiedzi + `ttl_s`; zegar widza nie ma znaczenia.
- nginx odpowiada na przeterminowany token **410**, na zły podpis 403. W 4.16.6 401/403 są krytyczne (bez ponowień), inne statusy do ponowienia; po 410 (np. po wybudzeniu uśpionej karty) ponowienie przechodzi przez plugin, który najpierw odnawia.

## Sekret

- `stream_secret` (env `VOD_STREAM_SECRET`): dokładnie `[A-Za-z0-9_-]{43,}` (32 losowe bajty w base64url); inne znaki psułyby cudzysłowy i zmienne w nginx. Wymagany przez `serve` przy ustawionym `storage_dir`; `vod doctor` sprawdza format. README podaje polecenie generujące.
- nginx: `vod.conf` włącza `/etc/nginx/conf.d/vod-stream-secret.inc` (`set $vod_stream_secret "…";`) i odmawia (403), gdy sekret jest pusty. Compose: szablon w `deploy/nginx/templates/` wypełniany przez obraz nginx, w compose `${VOD_STREAM_SECRET:?…}`. systemd: operator zapisuje plik; bez niego nginx nie wstaje (plik potrzebny zawsze, także bez nagrań; README).
- Zmiana sekretu unieważnia wszystkie linki: trwające seanse kończą się błędem 403, widz odświeża stronę. README opisuje to jako operację w ciszy.
- **Kontrola zgodności:** `serve` zapisuje plik kontrolny w `encoded/_check/stream/check.m3u8` (nazwa nie jest UUID-em, więc nie należy do żadnego nagrania); sweep zakodowanych plików pomija `_check` (test). `vod doctor` pobiera go podpisanym linkiem przez `VOD_NGINX_URL` (adres nginx z wnętrza sieci; domyślnie `base_url`). Trzy nazwane błędy: „nginx i aplikacja mają różne sekrety” (403), „nginx nie widzi plików nagrań” (404 albo brak uprawnień), „nie można połączyć się z nginx” (DNS, TLS, połączenie). Location nginx dla `/stream/` przyjmuje `_check` w miejscu `asset_id` tylko dla tego jednego pliku.

## Uprawnienia do plików

Wspólna grupa; pliki strumienia czytelne dla grupy (decyzja autora PR).
- Do `encoded/` piszą: `encoder` (pakowanie i publikacja strumieni, także repack) i `serve` (plik kontrolny). `worker` nie pisze.
- Po pakowaniu, przed publikacją, encoder jawnie ustawia drzewo strumienia: katalogi `0750`, pliki `0640` (niezależnie od umask procesu i od Shaka Packagera); test sprawdza tryby opublikowanego strumienia przy umask 077. `encoded/` i `encoded/<id>/` `0750`. Oryginały i pliki robocze bez zmian.
- Grupa: Docker — `encoder` i `serve` działają jako `65532:${VOD_NGINX_GID:-101}` (101 to grupa `nginx` w obrazie nginx); systemd — `www-data` w grupie `vod`.
- **Pliki z S4 na dysku:** jednorazowa komenda `vod media:fix-permissions` (idempotentna: grupa i tryby całego `encoded/` jak wyżej), krok w README wdrożenia. `vod doctor` sprawdza grupę i tryby katalogu `stream` każdego gotowego nagrania i zgłasza te, które wymagają komendy. Test na katalogu w układzie z S4.

## Wersjonowane katalogi strumienia

Decyzja autora PR, po przeglądzie: zamiast podmieniać `stream/` w miejscu (chwilowe 404, zgodność bajtów tylko przy tej samej wersji packagera, nowy init z starymi segmentami po aktualizacji) każde pakowanie publikuje nowy katalog `stream-<n>/` obok poprzedniego, a baza zapamiętuje bieżący (`assets.stream_dir`). Sesja zapisuje katalog, od którego zaczęła, i odnowienie podpisuje ten sam; nowe sesje dostają bieżący. Poprzedni katalog znika po tym samym okresie łaski co zastąpione nagranie. Dzięki temu repack napisów nigdy nie zmienia plików pod trwającym seansem; nowe napisy widz dostaje przy następnym otwarciu odtwarzacza (panel mówi to redaktorowi po wgraniu). Wzorzec nginx przyjmuje `stream` (nagrania z S4) i `stream-[0-9]+`; `stream.old-N` i rungi mp4 są nieosiągalne.

## Podział na PR-y

1. **Dostarczanie strumienia i podgląd w panelu** (szczegóły niżej).
2. **Okres łaski i wersjonowane katalogi:** kolumna `superseded_at`, katalogi `stream-<n>` z `assets.stream_dir` i datą wycofania poprzedniego; pliki zastąpionych nagrań i wycofanych katalogów znikają po okresie łaski (config, domyślnie 6 h) w obu miejscach, które dziś usuwają (zaraz po zastąpieniu i sweep), także po restarcie. Kontrola wolnego miejsca liczy pliki w okresie łaski. Komunikat w panelu po zmianie napisów. Musi wejść przed PR 3.
3. **Darmowy tytuł dla widza:** przełącznik w formularzu tytułu, entitlement (`free_offer`, bez terminu; termin to S6), przycisk „Oglądaj” (niezalogowany → logowanie i powrót), strona odtwarzacza w motywie (Shaka UI, napisy, watermark z e-mailem widza jako odstraszacz przy nagrywaniu ekranu), sesje `viewer` w tej samej tabeli.
4. **Sesja odtwarzania:** pozycja i heartbeat co 30 s, wznowienie, `PlaybackSessionStarted` (pod S6), skróty klawiszowe.

Wycofanie publikacji albo usunięcie tytułu: nowe tokeny nie są wydawane, odnowienia odmawiają, wydane działają do terminu (≤ 10 min); pliki zostają.

## PR 1 — dostarczanie strumienia i podgląd

- **Port `MediaURLSigner`** (media): `Sign(sid, assetID, dir string, now time.Time) (StreamURL, error)`, `StreamURL{Base string; TTL time.Duration}`; implementacja `securelink` jak wyżej (`sig` = base64url bez paddingu z MD5). Termin 10 min.
- **Tabela `playback_sessions`** jak wyżej, z `stream_dir`; PR 1 tworzy tylko sesje `preview`.
- **nginx:** `location ~ "^/stream/(?<exp>[0-9]+)/(?<sig>[A-Za-z0-9_-]{22})/(?<sid>[A-Za-z0-9_-]{22})/(?<asset>[0-9a-f-]{36})/(?<file>stream(?:-[0-9]+)?/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+\.(?:m3u8|mpd|mp4|m4s|vtt))$"` plus wąski wariant dla pliku kontrolnego. Pusty sekret → 403; zły podpis → 403; przeterminowany → 410. `alias` na `encoded/$asset/$file`, `disable_symlinks on from=<katalog encoded>`; `m3u8`/`mpd`/`vtt` z `Cache-Control: no-cache`, `m4s`/`mp4` z `private, max-age=600`; typy MIME HLS/DASH; własny format logu z `$sid`, `$asset`, `$file`, statusem i IP, bez `sig`. Kontener nginx montuje `storage/encoded` tylko do odczytu.
- **Token dla redakcji:** `POST /admin/titles/{id}/recording/stream` → nowa sesja podglądu dla nagrania oglądanego; `POST /admin/stream-sessions/{sid}/renew` → odnowienie (sprawdzenia jak wyżej). Ochrona CSRF jak reszta panelu. Brak gotowego nagrania → 404; bez logowania → 401 JSON.
- **Podgląd w panelu:** przy gotowym nagraniu przycisk „Podgląd” rozwija odtwarzacz z wyborem napisów. Gdy strumień nie odpowiada (np. lokalnie `vod serve` bez nginx), podgląd pokazuje komunikat; README dla deweloperów to opisuje.
- **Uprawnienia i sekret:** jawne tryby po pakowaniu, grupa w compose, `vod media:fix-permissions`, plik kontrolny, `vod doctor` (format sekretu, tryby, kontrola przez nginx).
- **Testy:**
  - nginx (prawdziwy, z konfiguracji wdrożenia): poprawny token → 200 dla playlisty i segmentu w `stream/` i `stream-2/`; brak tokenu, zły podpis, token innego nagrania, innej sesji → 403; przeterminowany → 410; pusty sekret → 403 także z „poprawnym” podpisem; rung mp4, `stream.old-1/`, `originals/`, `..` → 403/404; w logu jest `sid`, nie ma `sig`;
  - sekret: niedozwolone znaki i za krótki odrzucane przez config i `vod doctor`; `serve` z `storage_dir` bez sekretu nie wstaje;
  - odnawianie: bez logowania → 401 JSON; cudzy `sid` → 403; konto przestało być redaktorem → 403; po tym, jak nowsze nagranie stało się oglądanym, odnowienie podpisuje stare `asset`; `no-store`;
  - pliki: opublikowany strumień ma `0750`/`0640` przy umask 077; `fix-permissions` naprawia katalog w układzie z S4; sweep po `OrphanAge` zostawia `_check`;
  - `vod doctor`: inny sekret w nginx, brak uprawnień, brak połączenia → trzy różne komunikaty;
  - e2e (chromedp, prawdziwy nginx przed `vod serve`, `encoded/` zamontowany, sekret z testu): podgląd odtwarza fixture z S4 (`playing`); start z już przeterminowanym linkiem → w logu nginx 410, potem 200 i odtwarzanie trwa; z wyłączonym MSE → komunikat „zaktualizuj przeglądarkę”.

## Co zostaje wykonawcy

Nazwy pakietów i plików, wygląd przycisku podglądu, dodatkowe pola JSON-a, szczegóły MIME i formatu logu w granicach powyżej.
