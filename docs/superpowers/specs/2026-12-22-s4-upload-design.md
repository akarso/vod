# S4, PR 2: wgrywanie nagrania: projekt

## Po co

Admin lub redaktor wgrywa nagranie spektaklu z panelu. Plik ma dziesiątki GB, więc wgrywanie musi przetrwać zerwane połączenie i zamknięcie karty, pokazywać postęp i dać się wstrzymać. Oryginał zostaje na dysku do encodingu (PR 3), ponownego encodingu i DRM. Ten PR kończy się zapisanym oryginałem i zdarzeniem `AssetUploaded`; przetwarzanie, status encodingu i odtwarzanie przychodzą później.

## Cele

- Wznawialne wgrywanie (protokół tus) tylko dla zalogowanych użytkowników panelu (`admin`, `editor`).
- Postęp, wstrzymanie, wznowienie, anulowanie; wznowienie także po przeładowaniu strony (plik trzeba wskazać ponownie: przeglądarka nie pozwala inaczej).
- Jedno nagranie na tytuł (decyzja autora, wariant A). Nowe wgranie zastępuje poprzednie.
- Oryginał poza katalogiem publicznym (`media/` serwuje nginx), za portem `Storage`.
- Odmowa przed wysłaniem bajtów, gdy plik za duży albo brakuje miejsca na dysku.
- Porzucone, niedokończone wgrania sprzątane automatycznie.

## Poza zakresem

- FFprobe, encoding, status encodingu, miniatury, napisy (PR 3–4).
- Usuwanie nagrania z panelu, lista starszych nagrań, kilka nagrań na tytuł (zwiastun, dodatki).
- Adapter S3.
- Wgrywanie bez JavaScriptu: tus wymaga JS. Bez JS sekcja pokazuje komunikat (wyjątek od zasady „panel działa bez JS”, świadomy).

## Antycele

- Oryginał dostępny pod publicznym adresem.
- Utrata działającego nagrania przez nieudane nowe wgranie.
- Dysk zapełniony do zera (baza i logi na tym samym serwerze).

## Podejścia

1. **tusd jako biblioteka w `serve` (wybrane).** Roadmapa już to ustaliła (tabela zależności: „tusd jako biblioteka”). Jedna binarka, auth i CSRF panelu bez zmian, hooki w Go. Zależności: `tusd/v2` (pakiety `handler`, `filestore`, `filelocker`) i `tus/lockfile`, sprawdzone na czystym module.
2. Osobny proces `tusd` z hookami HTTP: druga usługa w compose/systemd, auth przez hooki, więcej ruchomych części. Odrzucone.
3. Własny upload kawałkami bez tus: wznawianie, blokady i protokół do napisania od zera, bez gotowego klienta. Odrzucone.

## Model

Moduł `media` (dziś pusty).

- Tabela `assets`: `id uuid`, `title_id uuid` (FK `titles`, `ON DELETE RESTRICT`), `state text` (`uploaded`, `superseded`; PR 3 dopisze kolejne), `original_key text` (klucz w `Storage`), `original_name text` (nazwa pliku od użytkownika, tylko do wyświetlenia), `size_bytes bigint`, `upload_id text UNIQUE` (id uploadu tus; idempotencja zakończenia), `uploaded_by uuid`, `created_at`.
- Bieżące nagranie tytułu: najnowszy asset w stanie innym niż `superseded`.
- Zastąpienie: po zakończeniu nowego wgrania assety tytułu, które nigdy nie były gotowe (w tym PR: wszystkie poprzednie), przechodzą w `superseded`, a ich oryginały są usuwane po commicie. Gotowy asset (od PR 3) zostaje, dopóki nowy nie będzie gotowy; tę regułę implementuje PR 3, tu tylko ją zapisujemy.
- Zdarzenie `AssetUploaded` `{asset_id, title_id, size_bytes, by_user_id}` w tej samej transakcji co wiersz. Bez odbiorców (PR 3 doda probe).

## Storage

- Nowa konfiguracja `storage_dir` / `VOD_STORAGE_DIR`. Puste = wgrywanie wyłączone, sekcja w panelu pokazuje komunikat (jak zdjęcia bez `media_dir`).
- Układ: `<storage>/uploads/` (pliki tus w trakcie: `<id>` i `<id>.info`), `<storage>/originals/<upload_id>.<ext>` (id uploadu tus: powtórzone zakończenie trafia w ten sam plik).
- Port `media/app.Storage`: `Adopt(ctx, srcPath, key string) error` (przeniesienie pliku z `uploads/` do klucza, rename w obrębie jednego systemu plików), `Delete(ctx, key) error` (brak pliku = nil), `Stat(ctx, key) (int64, error)`. Adapter local FS na `os.Root`, klucze tylko pod `originals/`.
- `storage_dir` musi być na jednym systemie plików z `uploads/` (rename); `doctor` sprawdza zapis i podaje wolne miejsce.

## Wgrywanie

- Trasa `/admin/uploads/` (handler tusd), za `RequireAdmin`; `POST`/`PATCH`/`DELETE` za `SameOrigin`. Pobieranie przez tus wyłączone (`DisableDownload`).
- Klient: tus-js-client (zvendorowany jak Alpine: wersja, źródło, SHA256), kawałki po 32 MiB, `retryDelays` [0, 3 s, 10 s, 30 s, 60 s], metadane `title_id`, `filename`, `filetype`. `Upload-Length` wymagany (bez odroczonej długości).
- Przed utworzeniem (hook `PreUploadCreate`): tytuł istnieje; nazwa pliku z rozszerzeniem z listy `mp4 mov mkv mxf m4v webm avi` (prawdziwa walidacja to FFprobe w PR 3); rozmiar ≤ `upload_max_bytes` (domyślnie 200 GB) → inaczej 413; wolne miejsce w `storage_dir` ≥ rozmiar + `upload_reserve_bytes` (domyślnie 20 GB) → inaczej 507 z komunikatem. Odmowa wraca do panelu jako komunikat przy formularzu.
- Po zakończeniu (hook `PreFinishResponse`, przed odpowiedzią na ostatni PATCH): przenieś plik do `originals/<upload_id>.<ext>`, potem w jednej transakcji wiersz `assets`, zastąpienie poprzednich, zdarzenie. Ten sam `upload_id` drugi raz = nic nie rób (powtórka). Błąd bazy po przeniesieniu: odpowiedź 500 z komunikatem „Plik wgrany, ale nie zapisany. Spróbuj ponownie.”; osierocony oryginał sprząta sweep (niżej).
- Anulowanie: `DELETE` tus (rozszerzenie termination) usuwa niedokończony plik.
- Sweep w `serve` co godzinę: niedokończone wgrania bez zmian od 7 dni i oryginały bez wiersza `assets` starsze niż 24 h są usuwane (log, liczba).

## Panel

Na stronie edycji tytułu nowa sekcja „Nagranie” między publikacją a zdjęciami.

- Stan: brak nagrania / „Wgrane: nazwa, rozmiar, data, kto; czeka na przetwarzanie” (PR 3 zamieni na status encodingu).
- Formularz: wybór pliku (`accept` z listy rozszerzeń), „Wyślij”, w trakcie „Wstrzymaj” / „Wznów” / „Anuluj”, `<progress>` i tekst w `aria-live="polite"` (procent, „4,5 z 10 GB”, szacowany czas), aktualizowany najwyżej raz na sekundę.
- Po przeładowaniu z niedokończonym wgraniem tego tytułu (tus-js-client `findPreviousUploads`, localStorage): „Masz niedokończone wgrywanie pliku X (45%). Wskaż ten sam plik, aby wznowić.”; wybranie pliku o tej samej nazwie i rozmiarze wznawia.
- Ostrzeżenie przy zamykaniu karty w trakcie (`beforeunload`).
- Po zakończeniu strona przeładowuje się (PRG-podobnie) i pokazuje stan.
- Wygasła sesja w trakcie: komunikat „Sesja wygasła. Zaloguj się w nowej karcie; wgrywanie wznowi się z miejsca przerwania.”
- Bez JS: „Wgrywanie nagrań wymaga JavaScriptu.” Bez `storage_dir`: komunikat o `VOD_STORAGE_DIR`.

## Wdrożenie

- nginx: `location ^~ /admin/uploads/` z `client_max_body_size 40m` (kawałek 32 MiB + zapas), `proxy_request_buffering off`, `proxy_read_timeout 300s`; reszta bez zmian.
- compose: `./storage:/srv/vod/storage` do zapisu tylko w `vod` (worker dostanie dostęp w PR 3). README: założenie katalogu z właścicielem 65532.
- systemd: `ReadWritePaths` i `ExecStartPre=+install -d` dla `/srv/vod/storage` w `vod.service`.
- `doctor`: `storage_dir` istnieje, zapis (bez zakładania), wolne miejsce.
- Konfiguracja: `storage_dir`, `upload_max_bytes`, `upload_reserve_bytes` w `config.example.yaml`, env i README.

## Testy

- Domain/app: zastąpienie, idempotencja zakończenia, odmowy hooka (fake `Storage`, fake repo).
- Postgres: wiersz + zdarzenie w jednej transakcji, `upload_id` unikalny, zastąpienie.
- HTTP na prawdziwym handlerze tusd (żądania tus z testu: POST, PATCH kawałkami, HEAD po „zerwaniu”, wznowienie od offsetu): bez sesji, cross-site 403, nieznany tytuł, za duży plik 413, brak miejsca 507 (fake miernika miejsca), zakończenie tworzy asset i przenosi plik, DELETE anuluje.
- Sweep: stare niedokończone i osierocone usuwane, świeże zostają.
- nginx (testcontainers, jak test zdjęć): 33 MiB PATCH przechodzi do aplikacji, 41 MiB → 413.
- E2E: wgranie małego pliku przez tus-js-client z kawałkiem 1 MiB (parametr testowy), postęp dochodzi do 100%, stan „Wgrane…”, axe.

## Zostawione wykonawcy

- Nazwy komunikatów i klucze i18n, wygląd paska postępu.
- Interwał i implementacja sweepu (goroutine jak `purgeIdentity`).
- Jak przekazać testowy rozmiar kawałka do E2E (np. atrybut `data-chunk` ustawiany z konfiguracji tylko w testach).
