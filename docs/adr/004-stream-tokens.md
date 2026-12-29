# ADR-004: Linki do strumienia podpisywane dla nginx (`secure_link`)

**Status:** zaakceptowany 2026-12-29 (S5; projekt: `docs/superpowers/specs/2026-12-28-s5-playback-design.md`).

- **Decyzja:** nginx sprawdza każdy plik strumienia modułem `secure_link`, bez aplikacji. URL `/stream/<expires>/<sig>/<sid>/<asset_id>/<katalog>/<plik>`; `sig` = base64url bez paddingu z MD5 napisu `<expires><sid><asset_id><katalog> <sekret>` (`secure_link_md5 "$secure_link_expires$sid$asset$dir $vod_stream_secret"`). Termin domyślnie 10 min; odtwarzacz odnawia link przez aplikację, która przy każdym odnowieniu sprawdza prawo do oglądania.
- **Dlaczego:** względne adresy w playlistach dziedziczą prefiks (bez przepisywania manifestów); zero ruchu do Go na segment; `sid` w logu nginx wskazuje sesję, a przez nią konto; bez ciasteczka, więc Chromecast (S9) pobierze adresy.
- **Odrzucone:** `auth_request` z ciasteczkiem (żądanie do Go na każdy segment, ciasteczko nie przejdzie na Cast); token w query (względne adresy go gubią); link bez sesji (przekazany link nie wskazuje nikogo).
- **Reguły, których nie wolno luzować:** `sid` ma dokładnie 22 znaki, `asset_id` 36, katalog stoi na końcu przed spacją — tylko dlatego podpisywany napis jest jednoznaczny. Sekret: `[A-Za-z0-9_-]{43,}` (inne znaki psują cudzysłowy i zmienne nginx). Pusty sekret w nginx → 403.
- **Koszt:** MD5 (jedyna funkcja modułu) jest akceptowalne przy krótkim terminie i sekrecie z 32 losowych bajtów. Przekazany link działa do terminu. Zmiana sekretu unieważnia wszystkie linki naraz.
