# S5 — Odtwarzanie darmowego tytułu (projekt)

## Po co

Bramka G1: pierwszy film od wgrania do odtworzenia. Zalogowany widz ogląda tytuł oznaczony jako darmowy i wznawia od miejsca przerwania. Pliki strumienia są dostępne tylko z ważnym, krótkotrwałym tokenem; nie ma publicznego URL do nagrań.

## Cele, poza zakresem, czego unikać

- Cele: token na manifestach i segmentach sprawdzany w nginx; podgląd nagrania dla redakcji; przełącznik „darmowy dla zalogowanych” na tytule (decyzja autora: wariant A); prawo do oglądania (entitlement) ze źródłem `free_offer`; strona odtwarzacza w motywie z napisami i watermarkiem (e-mail widza); sesja odtwarzania z pozycją wznowienia; zastąpione nagranie nie znika widzowi w trakcie seansu.
- Poza zakresem: wypożyczenia i wygasanie (S6), zakup (S7), kody (S8), Chromecast i AirPlay (S9), DRM, nadawanie dostępu pojedynczym widzom przez redakcję (źródło `admin` zostaje w modelu, bez panelu).
- Czego unikać: ruch do aplikacji przy każdym segmencie; token, który przeżywa seans o dni; ścieżka, przez którą nginx mógłby wydać oryginał albo pliki robocze; wiązanie tokenu z ciasteczkiem (zablokowałoby Cast w S9).

## Podejścia do tokenu (ADR-004)

1. **nginx `secure_link`, token w ścieżce (wybrane, decyzja autora PR):** URL `/stream/<expires>/<sig>/<asset_id>/<plik>`; podpis obejmuje termin i id nagrania, więc jeden token działa na wszystkie pliki jednego nagrania, a względne adresy w playlistach dziedziczą prefiks bez przepisywania manifestów. nginx sprawdza podpis sam, bez aplikacji. Odnowienie: odtwarzacz co kilka minut pobiera nowy prefiks i podmienia go w żądaniach (filtr żądań Shaka Playera).
2. `auth_request` do aplikacji z ciasteczkiem: najprostsze cofanie dostępu, ale żądanie do Go przy każdym segmencie (2 h seansu, 6 s segmenty, kilka ścieżek) i ciasteczko nie przejdzie na Chromecast.
3. `secure_link` z tokenem w query: względne adresy w playlistach gubią query, trzeba by przepisywać manifesty albo każde żądanie w odtwarzaczu; bez zysku wobec 1.

Konsekwencje 1: `secure_link_md5` to MD5 z sekretem (jedyna funkcja modułu); przy krótkim terminie i sekrecie ≥ 32 bajtów akceptowalne. Token nie jest związany z widzem: przekazany dalej działa do terminu (10 min). „Cudzy token” z kryteriów S5 to token innego nagrania → 403. Wiązanie z widzem (watermark) jest wizualne.

## Podział na PR-y

1. **Dostarczanie strumienia i podgląd w panelu** (szczegóły niżej).
2. **Opóźnione usuwanie zastąpionych nagrań:** zamiast od razu po `AssetReady` pliki zastąpionego nagrania znikają po okresie łaski (config, domyślnie 6 h); do tego czasu odnawianie tokenu dla trwającej sesji starego nagrania działa. Musi wejść przed PR 3 (pierwsi widzowie).
3. **Darmowy tytuł dla widza:** przełącznik w formularzu tytułu, entitlement (`free_offer`, bez terminu; termin to S6), przycisk „Oglądaj” na stronie tytułu (niezalogowany → logowanie i powrót), strona odtwarzacza w motywie (Shaka UI, napisy, watermark z e-mailem widza), wydawanie tokenu tylko z ważnym entitlementem i dla opublikowanego tytułu z gotowym nagraniem.
4. **Sesja odtwarzania:** `PlaybackSession`, heartbeat z pozycją (np. co 30 s), wznowienie od zapisanej pozycji, zdarzenie `PlaybackSessionStarted` (pod S6), skróty klawiszowe; odnawianie tokenu przez sesję.

## PR 1 — dostarczanie strumienia i podgląd

- **Port `MediaURLSigner`** (media): `Sign(assetID string, now time.Time) (StreamURL, error)`, gdzie `StreamURL{Base string; Expires time.Time}`; `Base` = `/stream/<expires>/<sig>/<asset_id>/`. Implementacja `securelink`: `sig` = base64url bez paddingu z MD5 z `"<expires><asset_id> <secret>"` (format `secure_link_md5 "$secure_link_expires$asset $secret"`). Termin: 10 min.
- **Config:** `stream_secret` (env `VOD_STREAM_SECRET`, ≥ 32 znaki). Wymagany tylko przez `serve` i tylko przy ustawionym `storage_dir`; `encoder`, `worker` i komendy go nie potrzebują (decyzja autora PR). `vod doctor` sprawdza, że jest ustawiony i dość długi.
- **Sekret w nginx:** plik `/etc/nginx/conf.d/vod-stream-secret.inc` z `set $vod_stream_secret "…";`, włączany przez `vod.conf` (końcówka `.inc`, więc domyślne `conf.d/*.conf` go nie wciąga). Docker Compose: szablon w `deploy/nginx/templates/`, który obraz nginx wypełnia z `VOD_STREAM_SECRET` przy starcie (envsubst z `/etc/nginx/templates`; ta sama zmienna z `.env` co dla `vod`). systemd/nginx na hoście: README wdrożenia każe zapisać ten plik z tej samej wartości. README opisuje objaw niezgodnych sekretów (każdy strumień 403) w rozwiązywaniu problemów (decyzja autora PR).
- **nginx:** `location ~ "^/stream/(?<exp>[0-9]+)/(?<sig>[A-Za-z0-9_-]{22})/(?<asset>[0-9a-f-]{36})/(?<file>stream/[A-Za-z0-9_./-]+)$"` z `secure_link $sig,$exp`; brak/zły podpis → 403, przeterminowany → 403 (ten sam kod; odtwarzacz i tak odnawia). `alias` na `storage_dir/encoded/$asset/$file`, `disable_symlinks on`, tylko rozszerzenia `m3u8|mpd|mp4|m4s|vtt`, typy MIME dla HLS/DASH, `Cache-Control: private`. Poza `stream/` nic z `encoded/` (rungi mp4) ani `originals/` nie jest osiągalne. Kontener nginx dostaje `storage_dir/encoded` tylko do odczytu.
- **Wydawanie tokenu dla redakcji:** `GET /admin/titles/{id}/recording/stream` (zalogowany redaktor, ta sama ochrona co reszta panelu) → JSON `{"base": "...", "expires": "RFC3339", "hls": "master.m3u8", "dash": "manifest.mpd"}` dla nagrania oglądanego (ready) tytułu; brak → 404. Ten sam endpoint służy do odnowienia. Podgląd dotyczy tylko nagrania oglądanego: tylko ono ma opublikowany strumień (nowsze w przetwarzaniu jeszcze go nie ma, zastąpione ma pliki usuwane).
- **Podmiana `stream/` przy repacku (napisy):** zostaje jak w S4 (krótka przerwa przy zamianie katalogów; odtwarzacz ponawia żądanie). Segmenty obrazu i dźwięku po repacku mają te same nazwy i treść, zmieniają się tylko ścieżki napisów. Wersjonowane katalogi strumienia nie wchodzą do S5 (decyzja autora PR; koszt: rzadkie zacięcie u widza w chwili zmiany napisów).
- **Podgląd w panelu:** przy gotowym nagraniu przycisk „Podgląd” rozwija odtwarzacz (Shaka Player 4.16.6 z UI, zvendorowany w `web/admin/static/vendor/` z licencją Apache-2.0, bez npm). Napisy z nagrania wybieralne w odtwarzaczu. Odnawianie: filtr żądań podmienia prefiks `/stream/…/<asset_id>/` na świeży, pobierany na minutę przed terminem.
- **Testy:** podpis zgodny z nginx (test z prawdziwym nginx z konfiguracji wdrożenia, jak dotychczasowe testy nginx): poprawny token → 200 dla playlisty i segmentu; brak tokenu, zły podpis, przeterminowany, token innego nagrania → 403; ścieżka do rungu mp4 i do `originals/` z poprawnym tokenem → 403/404; endpoint tokenu: bez logowania → przekierowanie na logowanie, tytuł bez gotowego nagrania → 404; e2e (chromedp): podgląd w panelu odtwarza fixture strumienia z S4 (zdarzenie `playing`) przez prawdziwy nginx z konfiguracji wdrożenia (kontener przed `vod serve`, katalog `encoded/` zamontowany, sekret wygenerowany w teście), bez testowej trasy `/stream/` w aplikacji (decyzja autora PR).

## Co zostaje wykonawcy

Nazwy pakietów i plików, dokładny wygląd przycisku podglądu, postać JSON-a poza polami wyżej, wybór MIME/nagłówków w nginx w granicach powyżej.
