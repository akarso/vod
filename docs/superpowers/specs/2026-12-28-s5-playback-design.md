# S5 — Odtwarzanie darmowego tytułu (projekt)

## Po co

Bramka G1: pierwszy film od wgrania do odtworzenia. Zalogowany widz ogląda tytuł oznaczony jako darmowy i wznawia od miejsca przerwania. Pliki strumienia są dostępne tylko z ważnym, krótkotrwałym tokenem; nie ma publicznego URL do nagrań.

## Cele, poza zakresem, czego unikać

- Cele: token na manifestach i segmentach sprawdzany w nginx; podgląd nagrania dla redakcji; przełącznik „darmowy dla zalogowanych” na tytule (decyzja autora: wariant A); prawo do oglądania (entitlement) ze źródłem `free_offer`; strona odtwarzacza w motywie z napisami i watermarkiem (e-mail widza); sesja odtwarzania z pozycją wznowienia; ani zastąpione nagranie, ani zmiana napisów nie przerywa widzowi seansu.
- Poza zakresem: wypożyczenia i wygasanie (S6), zakup (S7), kody (S8), Chromecast i AirPlay (S9), DRM, nadawanie dostępu pojedynczym widzom przez redakcję (źródło `admin` zostaje w modelu, bez panelu).
- Czego unikać: ruch do aplikacji przy każdym segmencie; token, który przeżywa seans o dni albo utratę prawa do oglądania o więcej niż jeden termin; ścieżka, przez którą nginx mógłby wydać oryginał albo pliki robocze; nginx, który przy złej konfiguracji przepuszcza zamiast odmawiać; wiązanie tokenu z ciasteczkiem (zablokowałoby Cast w S9).

## Podejścia do tokenu (ADR-004)

1. **nginx `secure_link`, token i sesja w ścieżce (wybrane, decyzja autora PR):** URL `/stream/<expires>/<sig>/<sid>/<asset_id>/<katalog>/<plik>`; podpis obejmuje termin, id sesji, id nagrania i katalog strumienia, więc przypięcie sesji do katalogu egzekwuje nginx, nie tylko odtwarzacz. Jeden token działa na wszystkie pliki jednego nagrania w jednej sesji, względne adresy w playlistach dziedziczą prefiks bez przepisywania manifestów, nginx sprawdza podpis bez aplikacji i zapisuje `sid` w logu, więc wyciek da się przypisać do sesji, a przez nią do konta. Bez ciasteczka: odbiornik Cast po prostu pobiera adresy.
2. `auth_request` z ciasteczkiem: żądanie do Go przy każdym segmencie, ciasteczko nie przejdzie na Chromecast.
3. `secure_link` z tokenem w query: względne adresy w playlistach gubią query.
4. `secure_link` bez sesji: przekazany link nie wskazuje nikogo (watermark nie pomaga, link zagra w VLC bez strony).

Konsekwencje 1: `secure_link_md5` to MD5 z sekretem (jedyna funkcja modułu); przy terminie 10 min i sekrecie z 32 losowych bajtów akceptowalne. Przekazany link działa do terminu; „cudzy token” z kryteriów S5 to token innego nagrania lub sesji → 403. Napis podpisywany `"<expires><sid><asset_id><katalog> <secret>"` jest jednoznaczny, bo `sid` (22 znaki) i `asset_id` (36) mają stałą długość wymuszaną wzorcem nginx, a katalog (bez spacji) stoi na końcu przed spacją; tych długości i tej kolejności nie wolno zmieniać. PR 1 zapisuje decyzję jako `docs/adr/004-stream-tokens.md` (dziś ADR-004 jest tylko w roadmapie).

## Sesje odtwarzania

Jedna tabela `playback_sessions` od PR 1 (decyzja autora PR): `id` (= `sid`, 22 znaki base64url z 16 losowych bajtów), `kind` (`preview` | `viewer`), `account_id` (redaktor albo widz), `title_id`, `asset_id`, `stream_dir`, `created_at`. PR 4 dodaje pozycję, heartbeat i zdarzenie. Sesja wskazuje konto, więc `sid` w logu nginx identyfikuje osobę. Sesja żyje tyle, co otwarty odtwarzacz (strona trzyma `sid` i odnawia go); każde otwarcie to nowa sesja, więc dwie karty czy dwa urządzenia nigdy nie dzielą `sid` (pod pozycję w PR 4 i reguły S6). Przeciw zalewowi wierszy: najwyżej 30 nowych sesji na konto na godzinę, ponad to 429 (decyzja autora PR, po przeglądzie). Trasa odnowienia podglądu przyjmuje tylko sesje `preview`, trasa widza tylko `viewer`.

Przechowywanie: sesje bez limitu do decyzji klienta (potrzebne w S6 i S10; zasady danych osobowych to track Z); logi nginx bez podpisu, rotowane po 14 dniach (README).

## Wydawanie i odnawianie

- **Każde odnowienie sprawdza to samo co wydanie** (decyzja autora PR, po przeglądzie): podgląd — konto nadal jest redaktorem; widz — tytuł opublikowany i ważne prawo do oglądania. Pomija tylko „czy to bieżące nagranie”: odnowienie jest przypięte do `sid` i jego `asset_id` (z sesji, nie z żądania) i nigdy nie przełącza na nowsze nagranie. Nagranie i katalog sesji muszą mieć pliki: nagranie gotowe albo zastąpione w okresie łaski, katalog bieżący albo wycofany w okresie łaski (PR 2); inaczej 404 „nagranie nie jest już dostępne”. Prawo `free_offer` jest ważne tylko, dopóki tytuł ma włączony przełącznik „darmowy” (sprawdzane przy wydaniu i każdym odnowieniu; wiersz zostaje jako zapis do raportów): wyłączenie przełącznika kończy oglądanie najpóźniej po jednym terminie (decyzja autora PR, pod S6). Utrata prawa działa więc najpóźniej po jednym terminie (≤ 10 min), także w środku seansu (pod S6).
- Odpowiedź JSON z `Cache-Control: no-store`: `{"sid","asset","base","ttl_s","hls","dash"}`; `base` = `/stream/<expires>/<sig>/<sid>/<asset_id>/<katalog>/`. Termin podawany jako pozostały czas `ttl_s`, nie zegar.
- Błędy odnowienia mają klasy, które odtwarzacz pokazuje: 401 „zaloguj się ponownie”; 403 „brak dostępu” (cofnięte prawo, cudza sesja); 404 „nagranie nie jest już dostępne, odśwież stronę” (np. koniec okresu łaski, gdy ktoś pauzował przez noc; świadomie przyjęte); 5xx i sieć „problem z połączeniem” (ponowienie z odstępem). Nigdy kręcące się kółko bez końca.

## Odtwarzacz i odnawianie w przeglądarce

- Shaka Player 4.16.6 z UI, zvendorowany (Apache-2.0, bez npm), z `streaming.preferNativeHls: false`; po `load()` sprawdzenie `getLoadMode()` == `MEDIA_SOURCE`, inaczej komunikat „zaktualizuj przeglądarkę” (iOS < 17.1 i każde inne odtwarzanie natywne omijałoby odnawianie). AirPlay i Cast: S9.
- **Odnawianie w pluginie schematu, nie w filtrze żądań** (sprawdzone w źródle 4.16.6: `NetworkingEngine` stosuje filtry żądań raz, a ponowienia wysyłają to samo żądanie; plugin schematu jest wołany przy każdej próbie z bieżącym URI). Plugin owija `HttpFetchPlugin` dla `http`/`https`, zarejestrowany z priorytetem `PluginPriority.APPLICATION` (rejestracja jest globalna dla strony; na stronie jest jeden odtwarzacz). Dopasowanie: `new URL(uri)`, `origin === location.origin` i ścieżka zaczyna się od `/stream/`; inne adresy idą bez zmian (test: adres z innej domeny nie dostaje prefiksu).
- **410 odnawia niezależnie od zegara:** gdy wysłanie kończy się statusem 410, plugin oznacza link jako nieaktualny, odnawia i wysyła ponownie raz w ramach tej samej próby. Wiele 410 naraz (obraz, dźwięk, napisy) czeka na jedno wspólne odnowienie; żądanie, którego link jest starszy niż bieżący, wysyła się od razu z bieżącym, bez kolejnego odnowienia.
- Nieudane odnowienie plugin odrzuca błędem `shaka.util.Error` z klasą (`auth` | `forbidden` | `gone` | `network`) w danych; UI mapuje klasę na komunikat z sekcji wyżej (zamiast ogólnego `BAD_HTTP_STATUS`). Zegar decyduje tylko o odnowieniu z wyprzedzeniem: gdy od odebrania minęła ponad połowa `ttl_s` według `performance.now()` albo według `Date.now()` (uśpienie, w którym zegar monotoniczny stał). Serwer podaje `ttl_s`, nie godzinę, więc przestawiony zegar widza nie szkodzi.
- nginx odpowiada na przeterminowany token **410**, na zły podpis 403 (w 4.16.6 401/403 są krytyczne, bez ponowień).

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
- **Pliki z S4 na dysku:** jednorazowa komenda `vod media:fix-permissions` (idempotentna: grupa i tryby całego `encoded/` jak wyżej), krok w README wdrożenia, uruchamiana jako właściciel plików, nigdy jako root: Docker `docker compose run --rm encoder media:fix-permissions`, systemd `sudo -u vod vod media:fix-permissions`. `vod doctor` sprawdza grupę i tryby katalogu `stream` każdego gotowego nagrania i zgłasza te, które wymagają komendy. Test na katalogu w układzie z S4.

## Wersjonowane katalogi strumienia

Decyzja autora PR, po przeglądzie: zamiast podmieniać `stream/` w miejscu (chwilowe 404, zgodność bajtów tylko przy tej samej wersji packagera) każde pakowanie publikuje nowy katalog `stream-<n>/` obok poprzednich.
- Tabela `asset_stream_dirs (asset_id, dir, state, created_at, retired_at)` ze stanami `pending` → `current` → `retired`; bieżący to jedyny `current` nagrania. Przed pakowaniem encoder w osobnej transakcji rezerwuje numer z licznika w bazie i wiersz `pending`; publikacja (rename) i oznaczenie `current` (z wycofaniem poprzedniego) następują po nim. Awaria po rezerwacji zostawia tylko nieużyty numer i wiersz `pending`, który sweep sprząta razem z katalogiem. Każde pakowanie od PR 2, także pierwsze, publikuje `stream-<n>`; nagrania z S4 dostają wiersz `stream` (`current`).
- **Twarde linki zamiast pełnej kopii** (decyzja autora PR, po przeglądzie): po repacku, przed publikacją, pliki identyczne bajtowo z plikami bieżącego katalogu zastępowane są twardymi linkami do nich (ten sam system plików; to nie dowiązania symboliczne, więc `disable_symlinks` nie przeszkadza). Przy tej samej wersji packagera nowe miejsce zajmują tylko ścieżki napisów i playlisty; inaczej pełna kopia, poprawność bez zmian. Usunięcie wycofanego katalogu tylko odlinkowuje pliki. Linia logu z oszczędzonymi bajtami.
- Sesja zapisuje katalog, od którego zaczęła; odnowienie podpisuje ten sam, a nowe sesje dostają bieżący. Każdy wycofany katalog ma własny termin: znika po okresie łaski liczonym od jego `retired_at`, niezależnie od innych.
- Sweep usuwa katalogi `stream-*` bez wiersza i wiersze `pending` starsze niż `OrphanAge` wraz z ich katalogami (dzięki rezerwacji katalog bez wiersza to prawdziwa sierota, bez założeń o czasie).
- Repack napisów nigdy nie zmienia plików pod trwającym seansem; nowe napisy widz dostaje przy następnym otwarciu odtwarzacza (panel mówi to redaktorowi po wgraniu). Wzorzec nginx przyjmuje `stream` i `stream-[0-9]+`; `stream.old-N` i rungi mp4 są nieosiągalne.
- Kod, który przechodzi po `encoded/` (sweep, liczenie miejsca, `fix-permissions`, kontrola trybów w `doctor`), pomija `_check` albo obsługuje go jawnie.

## Podział na PR-y

1. **Dostarczanie strumienia i podgląd w panelu** (szczegóły niżej).
2. **Okres łaski i wersjonowane katalogi:** kolumna `superseded_at`, tabela `asset_stream_dirs`; pliki zastąpionych nagrań i wycofanych katalogów znikają po okresie łaski (config, domyślnie 6 h) zamiast w obu miejscach, które dziś usuwają (zaraz po zastąpieniu i sweep). Usuwa okresowy sweep w `serve` (ma dostęp do `storage_dir`; `worker` go nie ma), na podstawie dat w bazie, więc działa po restarcie. Kontrola wolnego miejsca liczy pliki w okresie łaski (twarde linki raz). Komunikat w panelu po zmianie napisów. Odnawianie zastąpionego nagrania w okresie łaski, katalog sesji w podpisie z tabeli i testy: „po zastąpieniu odnowienie podpisuje stare nagranie i katalog”, „katalog usunięty → 404”, „repack z tym samym packagerem dodaje tylko bajty napisów”. Musi wejść przed PR 3.
3. **Darmowy tytuł dla widza:** przełącznik w formularzu tytułu, entitlement (`free_offer`, bez terminu; termin to S6), przycisk „Oglądaj” (niezalogowany → logowanie i powrót), strona odtwarzacza w motywie (Shaka UI, napisy, watermark z e-mailem widza jako odstraszacz przy nagrywaniu ekranu), sesje `viewer` w tej samej tabeli.
4. **Sesja odtwarzania:** pozycja i heartbeat co 30 s, wznowienie, `PlaybackSessionStarted` (pod S6), skróty klawiszowe.

Wycofanie publikacji albo usunięcie tytułu: nowe tokeny nie są wydawane, odnowienia odmawiają, wydane działają do terminu (≤ 10 min); pliki zostają.

## PR 1 — dostarczanie strumienia i podgląd

- **Port `MediaURLSigner`** (media): `Sign(sid, assetID, dir string, now time.Time) (StreamURL, error)`, `StreamURL{Base string; TTL time.Duration}`; implementacja `securelink`: `sig` = base64url bez paddingu z MD5 napisu `<expires><sid><asset_id><dir> <secret>`, czyli dokładnie wyrażenia nginx `secure_link_md5 "$secure_link_expires$sid$asset$dir $vod_stream_secret";`. Test podpisu porównuje z tym napisem znak po znaku. Termin 10 min.
- **Tabela `playback_sessions`** jak wyżej, z `stream_dir`; PR 1 tworzy tylko sesje `preview` i zawsze katalog `stream` (tabela katalogów i `stream-<n>` to PR 2). W PR 1 odnowienie dla zastąpionego nagrania → 404 (jego pliki są jeszcze usuwane od razu; okres łaski to PR 2).
- **nginx:** `location ~ "^/stream/(?<exp>[0-9]+)/(?<sig>[A-Za-z0-9_-]{22})/(?<sid>[A-Za-z0-9_-]{22})/(?<asset>[0-9a-f-]{36})/(?<dir>stream(?:-[0-9]+)?)/(?<rest>(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+\.(?:m3u8|mpd|mp4|m4s|vtt))$"`, `secure_link $sig,$exp`, `secure_link_md5` jak wyżej, `alias` na `encoded/$asset/$dir/$rest`; wąski wariant dla pliku kontrolnego z tymi samymi przechwyceniami (`asset` = `_check`, `dir` = `stream`, `rest` = `check.m3u8`). Pusty sekret → 403; zły podpis → 403; przeterminowany → 410. `disable_symlinks on from=<katalog encoded>`; `m3u8`/`mpd`/`vtt` z `Cache-Control: no-cache`, `m4s`/`mp4` z `private, max-age=600`; typy MIME HLS/DASH; własny format logu z `$sid`, `$asset`, `$dir`, `$rest`, statusem i IP, bez `sig`, tylko w locations `/stream/` (pola pochodzą z ich przechwyceń; późniejszy `if`/`map` z wyrażeniem regularnym w tych locations by je nadpisał). Kontener nginx montuje `storage/encoded` tylko do odczytu.
- **Token dla redakcji:** `POST /admin/titles/{id}/recording/stream` → nowa sesja podglądu dla nagrania oglądanego; `POST /admin/stream-sessions/{sid}/renew` → odnowienie (sprawdzenia jak wyżej). Obie trasy za wariantem strażnika panelu odpowiadającym 401 JSON zamiast przekierowania `RequireAdmin` na logowanie. Ochrona przed CSRF jak reszta panelu: kontrola tego samego pochodzenia (`Sec-Fetch-Site`/`Origin`, bez tokenu w formularzu), którą `fetch` z tej samej strony spełnia; test: odnowienie z obcego pochodzenia → 403. Brak gotowego nagrania → 404; bez logowania → 401 JSON.
- **Podgląd w panelu:** przy gotowym nagraniu przycisk „Podgląd” rozwija odtwarzacz z wyborem napisów. Gdy strumień nie odpowiada (np. lokalnie `vod serve` bez nginx), podgląd pokazuje komunikat; README dla deweloperów to opisuje.
- **Uprawnienia i sekret:** jawne tryby po pakowaniu, grupa w compose, `vod media:fix-permissions`, plik kontrolny, `vod doctor` (format sekretu, tryby, kontrola przez nginx).
- **Testy:**
  - nginx (prawdziwy, z konfiguracji wdrożenia): poprawny token → 200 dla playlisty i segmentu w `stream/` i `stream-2/`; brak tokenu, zły podpis, token innego nagrania, innej sesji → 403; przeterminowany → 410; pusty sekret → 403 także z „poprawnym” podpisem; rung mp4, `stream.old-1/`, `originals/`, `..` → 403/404; w logu jest `sid`, nie ma `sig`;
  - sekret: niedozwolone znaki i za krótki odrzucane przez config i `vod doctor`; `serve` z `storage_dir` bez sekretu nie wstaje;
  - odnawianie: bez logowania → 401 JSON; cudzy `sid` → 403; konto przestało być redaktorem → 403; obce pochodzenie → 403; sesja `viewer` na trasie podglądu → 403; zastąpione nagranie → 404; ponad 30 nowych sesji na godzinę → 429; `no-store`; link z innym katalogiem niż podpisany → 403 w nginx;
  - pliki: opublikowany strumień ma `0750`/`0640` przy umask 077; `fix-permissions` naprawia katalog w układzie z S4; sweep po `OrphanAge` zostawia `_check`;
  - `vod doctor`: inny sekret w nginx, brak uprawnień, brak połączenia → trzy różne komunikaty;
  - e2e (chromedp, prawdziwy nginx przed `vod serve`, `encoded/` zamontowany, sekret z testu): podgląd odtwarza fixture z S4 (`playing`); zegar pluginu cofnięty w teście (wstrzykiwany `now`), więc link wygasa bez odnowienia z wyprzedzeniem → w logu nginx 410, potem odnowienie i 200, odtwarzanie trwa; kilka 410 naraz → jedno odnowienie; adres z innej domeny przechodzi przez plugin bez zmian; z wyłączonym MSE → komunikat „zaktualizuj przeglądarkę”.

## Co zostaje wykonawcy

Nazwy pakietów i plików, wygląd przycisku podglądu, dodatkowe pola JSON-a, szczegóły MIME i formatu logu w granicach powyżej.
