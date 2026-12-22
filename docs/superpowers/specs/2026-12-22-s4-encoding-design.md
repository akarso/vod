# S4, PR 3: encoding nagrania: projekt

## Po co

Po wgraniu (PR 2) oryginał leży na dysku i nic się z nim nie dzieje. Ten PR zamienia go w drabinkę jakości gotową do packagingu (PR 4): admin widzi postęp, błąd, może anulować i ponowić. Encoding nie może spowalniać strony ani logowania (roadmapa S4: 503 z bramki logowania przy zagłodzonym CPU). Parametry i komendy pochodzą ze spike'u S0 (`docs/spikes/2026-12-22-s0-encoding.md`, skrypt `s0-encode.sh`).

## Cele

- Po zakończonym wgraniu nagranie samo trafia do kolejki: FFprobe, walidacja, encoding drabinki, audio, miniatura.
- Postęp (procent, szacowany czas), błąd z czytelnym komunikatem, anulowanie, ponowienie w panelu.
- Encoding w osobnym procesie z osobnym limitem CPU i niskim priorytetem; `serve` i `worker` bez zmian obciążenia.
- Przerwany proces (restart, deploy, awaria) nie zostawia joba „w trakcie” na zawsze ani nie uruchamia go dwa razy naraz.
- Oryginał zostaje nietknięty.

## Poza zakresem (PR 4 i dalej)

- Packaging (Shaka Packager), walidacja manifestów i segmentów, stan `ready` i zdarzenie `AssetReady`, przełączenie widzów na nową wersję.
- Import napisów WebVTT, `media:reencode`, kilka ścieżek audio, HDR (odrzucany z komunikatem, niżej).
- Wznawianie encodingu od miejsca przerwania (zawsze od początku).

## Antycele

- Encoding zagładza `serve` (logowanie admina 503, wolny katalog).
- Ten sam job działa w dwóch procesach naraz (podwójne zużycie CPU, rozjechane pliki).
- Niepełne pliki wyglądają na gotowe.
- Dysk zapełniony do zera przez encoding.

## Podejścia

1. **Własna tabela `encoding_jobs` z dzierżawą (lease) + osobny proces `vod encoder` (wybrane).** Proces bierze job `FOR UPDATE SKIP LOCKED`, odnawia dzierżawę co kilka sekund razem z postępem; wygasła dzierżawa (proces padł) wraca do kolejki. Anulowanie = flaga w wierszu, którą encoder widzi przy następnym odnowieniu. Postęp i tak musi być w naszej tabeli (panel go czyta), więc tabela jest potrzebna w każdym wariancie.
2. Job River na osobnej kolejce `encoding`. Odrzucone: River uznaje job działający dłużej niż `RescueStuckJobsAfter` (domyślnie 1 h) za zawieszony i uruchamia go ponownie; robi to lider klastra, czyli dowolny proces z klientem River (także `worker`). Encoding 2 h spektaklu trwa kilka godzin. Podniesienie progu dla całego klastra opóźnia ratowanie wszystkich innych jobów, a postęp i tak trzeba trzymać obok.
3. Encoding w procesie `worker`. Odrzucone przez roadmapę: limit CPU obejmowałby event bus i sprzątanie, a obraz `worker` (distroless) nie ma FFmpeg.

Wybór podejścia i reszty „jak” to decyzje autora projektu (użytkownik zostawił „jak”); użytkownik zdecydował wariant B zastępowania (niżej).

## Zastępowanie nagrania (decyzja użytkownika: wariant B)

- Gotowe nagranie (stan `ready`, od PR 4) zostaje odtwarzalne, dopóki nowe nie będzie gotowe; dopiero wtedy stare przechodzi w `superseded` (implementuje PR 4).
- W tym PR: nowe wgranie zastępuje wszystkie poprzednie nagrania tytułu, które nie są `ready` (czyli wszystkie, bo `ready` jeszcze nie ma), i **anuluje ich aktywne joby** (flaga anulowania; encoder przerywa w ciągu kilku sekund). Reguła w kodzie ma już warunek „nie `ready`”, żeby PR 4 tylko dodał stan.
- Pliki zastąpionych nagrań (oryginał, wynik encodingu) usuwane jak dziś po commicie / przez sweep.

## Model

- `assets.state` dostaje `encoded` (drabinka gotowa, czeka na packaging). Stany: `uploaded` → `encoded`; `superseded` z każdego. PR 4 doda `ready`. Stan przetwarzania (kolejka, w trakcie, błąd, anulowane) jest w jobie, nie w assecie.
- Tabela `encoding_jobs`: `id uuid`, `asset_id uuid` (FK `assets`), `state text` (`queued`, `running`, `succeeded`, `failed`, `cancelled`), `progress real` (0–1), `eta_seconds int null`, `error text null` (komunikat dla admina, po polsku), `error_detail text null` (ogon stderr FFmpeg, tylko log/panel admina), `cancel_requested bool`, `lease_owner text null`, `lease_until timestamptz null`, `lease_token uuid null` (nowy przy każdym wzięciu joba), `interruptions int` (ile razy dzierżawa wygasła), `created_by uuid null`, `created_at`, `started_at`, `finished_at`. Częściowy unikalny indeks: najwyżej jeden job `queued`/`running` na asset.
- Wynik probe zapisany w `assets` (kolumny nullable): `duration_ms`, `width`, `height` (po obrocie), `has_audio`. Rendycje: tabela `asset_renditions` (`asset_id`, `height_box` 1080/720/480/360, `width`, `height`, `bitrate_kbps`, `key`) albo JSON w assecie; wybór wykonawcy, ale PR 4 musi umieć je wyliczyć.
- Bieżący job nagrania = najnowszy job assetu.
- Zdarzenia z ADR-003 w tej samej transakcji co zmiana stanu: `EncodingStarted`, `EncodingFailed` (też anulowanie, z `reason`), `EncodingCompleted {asset_id, title_id}`. Bez odbiorców w tym PR (PR 4 podepnie packaging pod `EncodingCompleted`). `AssetProbed` pomijamy (probe jest krokiem joba, nikt na to nie czeka).
- Kolejkowanie: job `queued` wstawiany w tej samej transakcji co nowy asset (w `Insert`, obok `AssetUploaded`). Bez subskrybenta zdarzenia: to wnętrze jednego modułu, a zapis w jednej transakcji nie zależy od działającego `worker`.
- Migracja dodaje job `queued` dla bieżącego (nie `superseded`) nagrania każdego tytułu w stanie `uploaded`, bez joba (nagrania wgrane po PR 2). Decyzja autora: tanie, a bez tego takie nagrania nie miałyby jak ruszyć.

## Proces `vod encoder`

- Nowa komenda `vod encoder` (needsDB). Pętla: co `encoder_poll` (2 s) próbuje wziąć najstarszy job `queued` (`FOR UPDATE SKIP LOCKED`, ustawia `running`, `lease_owner` = host+pid, `lease_until = now + 60 s`). Jeden job naraz (`encoder_concurrency`, domyślnie 1; więcej tylko na dużym serwerze).
- Dzierżawa wygasła (`running` i `lease_until < now`): przy braniu joba encoder najpierw zwraca takie joby do `queued` (`interruptions+1`); przy `interruptions ≥ 3` → `failed` „Przetwarzanie przerwane 3 razy; sprawdź logi encodera.”.
- Co ≤ 5 s w trakcie: zapis `progress`, `eta_seconds`, przedłużenie `lease_until`, odczyt `cancel_requested`. Zapis odnowienia warunkowy na `lease_owner` = ja; 0 wierszy = straciłem joba → zabij FFmpeg, nic nie zapisuj.
- Kroki joba:
  1. FFprobe (JSON) na oryginale, walidacja (niżej).
  2. Sprawdzenie miejsca (potrzebna długość z probe): wolne w `storage_dir` ≥ 2 × szacunek drabinki (`długość × suma bitrate'ów wybranych szczebli i audio × 1,1`; drugi raz na packaging w PR 4) + `upload_reserve_gb` (ta sama rezerwa co przy wgrywaniu). Brak → `failed` „Za mało miejsca na dysku: potrzeba X GB, wolne Y GB.”. Decyzja autora: wgrywanie nie odejmuje trwających encodingów (rzadkie, rezerwa 20 GB to pokrywa).
  3. FFmpeg jednym przebiegiem: wszystkie szczeble + `audio.mp4` + osobno miniatura; do `storage_dir/work/<job_id>-<lease_token>/` (katalog per próba: proces, który stracił dzierżawę, sprząta tylko swój katalog).
  4. Po sukcesie: sprawdzenie wyników FFprobe (każdy plik: oczekiwane wymiary, długość ±1 s od źródła), `rename` katalogu do `storage_dir/encoded/<asset_id>/`, w jednej transakcji: job `succeeded`, asset `encoded` + metadane + rendycje, `EncodingCompleted`. Asset w międzyczasie `superseded` → wynik usunięty, job `cancelled`.
- Anulowanie: SIGTERM do FFmpeg (po 10 s SIGKILL), usunięcie `work/<job_id>/`, job `cancelled`.
- Zamknięcie procesu (SIGTERM do encodera): zabij FFmpeg, usuń katalog roboczy, job z powrotem `queued` (bez `interruptions+1`: to planowy restart), wyjście. `stop_grace_period` / `TimeoutStopSec` = 30 s.
- Kilka encoderów (inne hosty na wspólnym storage, `encoder_concurrency` > 1) jest dozwolone. Sprzątanie `work/`: przy starcie i co godzinę encoder usuwa katalogi, których `lease_token` nie należy do żadnego joba `running` z ważną dzierżawą (osierocone po awarii); nigdy cudzych żywych.
- Brak `ffmpeg`/`ffprobe` w `PATH` (lub w `encoder_ffmpeg` / `encoder_ffprobe`) → komenda kończy się błędem na starcie z nazwą brakującego programu.
- Priorytet: FFmpeg uruchamiany z `nice 19` i klasą I/O idle (wykonawca: `setpriority`/`ioprio_set` na procesie potomnym albo programy `nice`/`ionice` z obrazu). Limit rdzeni robi wdrożenie (niżej), nie kod.

## Parametry encodingu (ze spike'u S0)

- Drabinka „pudełek”: 1920×1080 / 5000k, 1280×720 / 2800k, 854×480 / 1200k, 640×360 / 600k; `maxrate` +7%, `bufsize` 2×. Szczebel jest, gdy źródło (po obrocie) ma `w ≥ box_w || h ≥ box_h`; najmniejszy zawsze. Skalowanie `force_original_aspect_ratio=decrease:force_divisible_by=2`, potem `setsar=1`.
- Filtry przed `split`: `fps=<r_frame_rate>` (zmienny klatkaż → stały); przy `field_order` tt/bb/tb/bt `bwdif=mode=send_frame`; `setsar=1`. Klatkaż > 30 fps (50/60) zostaje bez zmian.
- x264: preset z `encode_preset` (domyślnie `medium`, dozwolone `veryfast`…`slow`), `-profile:v high -pix_fmt yuv420p -force_key_frames "expr:gte(t,n_forced*2)" -sc_threshold 0`.
- Audio: pierwsza ścieżka audio, AAC 128k, 48 kHz, 2 kanały, `language=pol` (język z konfiguracji `default_language`, jeśli jest; inaczej `pol`). Brak audio → bez `audio.mp4`.
- Miniatura: `-ss <10% długości> -vf "thumbnail=n=120,scale=1280:-2,setsar=1" -frames:v 1 -q:v 3` → `thumb.jpg`.
- Postęp z `-progress pipe:1 -nostats`: `out_time_us / duration`; ETA z prędkości. Ogon stderr (ostatnie ~4 KB) do `error_detail` przy błędzie.

## Walidacja (FFprobe)

Odrzucenie = job `failed` z komunikatem, bez encodingu. Ponowienie nic nie da, więc panel przy takich błędach mówi „Wgraj inny plik”.

- FFprobe nie czyta pliku → „Nie udało się odczytać pliku. Czy to na pewno nagranie wideo?”.
- Brak strumienia wideo → „W pliku nie ma obrazu.”.
- Długość nieznana lub < 1 s → „Nagranie jest puste albo uszkodzone.”.
- Wymiary < 320×180 (po obrocie, krótszy bok < 180) → „Za niska rozdzielczość (W×H).”.
- HDR (`color_transfer` `smpte2084` lub `arib-std-b67`) → „Nagrania HDR nie są jeszcze obsługiwane. Wyeksportuj wersję SDR.”.
- Pionowe, 4K, 50/60 fps, brak audio, 5.1 → przyjmowane (4K skalowane w dół do 1080).

## Panel

Sekcja „Nagranie” na stronie tytułu (zamiast dzisiejszego „czeka na przetwarzanie”):

- „W kolejce do przetwarzania.” [Anuluj]
- „Przetwarzanie: 42%, zostało ok. 1 h 10 min.” `<progress>` [Anuluj]
- „Przetworzone: 2:01:33, jakości 1080p, 720p, 480p, 360p.” + miniatura (trasa admina serwująca `thumb.jpg` z `storage_dir`, za `RequireAdmin`). PR 4 zmieni na „gotowe do odtwarzania”.
- „Błąd: <komunikat>.” [Ponów] (przy błędach walidacji zamiast przycisku „Wgraj inny plik.”); `error_detail` w zwijanym `<details>`.
- „Anulowano.” [Ponów]
- Ponów = nowy job `queued` (dozwolone tylko, gdy ostatni job `failed`/`cancelled`). Anuluj = `cancel_requested` (job `queued` → od razu `cancelled`). POST za `SameOrigin` i CSRF jak reszta panelu, role `admin` i `editor`.
- Odświeżanie: gdy job `queued`/`running`, mały skrypt co 5 s pobiera `GET …/recording/status` (JSON: stan, procent, ETA, tekst) i podmienia sekcję; po zmianie stanu na końcowy przeładowuje stronę. Tekst w `aria-live="polite"`. Bez JS: stan z chwili wczytania + link „Odśwież”.
- Formularz wgrywania zostaje dostępny w każdym stanie (nowe wgranie zastępuje).
- Encoder nie działa (job `queued` dłużej niż 2 min i brak jakiegokolwiek żywego encodera): dopisek „Encoder nie odpowiada; sprawdź usługę vod-encoder.”. Wykrycie: bicie serca per instancja encodera (np. tabela `encoder_instances`) albo najnowsza dzierżawa; wybór wykonawcy.

## Wdrożenie

- Obraz: nowy cel w `Dockerfile` (np. `encoder`) na obrazie z FFmpeg z libx264 (Alpine `apk add ffmpeg` lub Debian), wersja FFmpeg przypięta i zapisana w README; binarka `vod` ta sama. Obraz `serve`/`worker` bez zmian (distroless).
- compose: usługa `encoder` z `command: ["encoder"]`, montaż `./storage` do zapisu (oryginały tylko do odczytu logicznie, ale ten sam katalog), `cpuset`/`cpus` z env (`VOD_ENCODER_CPUSET`, domyślnie bez limitu z komentarzem w README: zostawić 1–2 rdzenie dla `serve`), `stop_grace_period: 30s`.
- systemd: `vod-encoder.service`: `Nice=19`, `IOSchedulingClass=idle`, `CPUAffinity=`/`AllowedCPUs=` jako zakomentowany przykład, `ReadWritePaths=/srv/vod/storage`, `TimeoutStopSec=30`; README: instalacja `ffmpeg` z pakietów.
- Konfiguracja: `encode_preset`, `encoder_concurrency`, `encoder_ffmpeg`, `encoder_ffprobe` (domyślnie z `PATH`) w `config.example.yaml`, env (`VOD_ENCODE_PRESET` itd.), README.
- `doctor`: w procesie z dostępem do FFmpeg pokazuje wersję i obecność `libx264`; bez FFmpeg informacja „encoder: ffmpeg niedostępny w tym procesie” (to nie błąd: `serve` go nie ma).
- `make stress` przy encodingu w tle: opis w README/RUNBOOK, nie w CI.

## Testy

- Domain: wybór szczebli (1920×800, 1280×720, pion 1080×1920, 640×360 i mniejsze, 4K), budowa argumentów FFmpeg (filtry, `bwdif` tylko przy przeplocie, brak audio), parsowanie JSON FFprobe (fixtures z plików ze spike'u: obrót, przeplot, zmienny klatkaż, 5.1, HDR), reguły walidacji, szacunek miejsca.
- Postgres: kolejkowanie w transakcji z assetem, jeden aktywny job na asset, branie joba `SKIP LOCKED` przez dwóch konkurentów (tylko jeden wygrywa), wygasła dzierżawa wraca do kolejki / po 3 → `failed`, odnowienie po utracie dzierżawy zwraca 0, zastąpienie anuluje aktywny job, zdarzenia w tej samej transakcji.
- Encoder z prawdziwym FFmpeg (test pomijany, gdy brak `ffmpeg` w `PATH`; CI instaluje FFmpeg): krótkie syntetyczne źródło `lavfi testsrc` (np. 4 s, 640×360 + sine) → job `succeeded`, pliki w `encoded/<asset_id>/`, `progress` rośnie, anulowanie w trakcie zostawia `cancelled` i pusty `work/`, SIGTERM encodera zwraca job do `queued`, uszkodzony plik → `failed` z komunikatem walidacji.
- HTTP panelu: status JSON, Anuluj/Ponów (role, CSRF, niedozwolony stan → 409), miniatura bez sesji 403/redirect.
- E2E: tytuł z nagraniem w stanie „przetwarzanie” pokazuje postęp, po zmianie stanu w bazie (bez prawdziwego encodera) sekcja odświeża się sama; axe.

## Zostawione wykonawcy

- Rendycje jako tabela czy JSON; nazwy kolumn poza wymienionymi.
- Mechanizm wykrycia „encoder nie odpowiada”.
- Sposób ustawienia `nice`/`ionice` na FFmpeg.
- Dokładne odstępy odnowienia (≤ 5 s) i odpytywania (2 s), o ile spełnione: dzierżawa 60 s, anulowanie widoczne w ≤ 5 s.
- Wygląd sekcji, klucze i18n.
- Obraz bazowy encodera.
