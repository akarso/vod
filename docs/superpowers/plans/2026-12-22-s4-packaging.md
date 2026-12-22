# S4 PR 4: packaging — plan implementacji

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** zakodowane nagranie dostaje strumień HLS + DASH (CMAF, 6 s), sprawdzony, i stan `ready`; gotowe nagranie zostaje, dopóki nowe nie będzie gotowe.

**Architecture:** drugi krok tego samego joba encodera: po encodingu commit `encoded` (punkt kontrolny, job dalej `running`), potem Shaka Packager do katalogu roboczego, walidacja manifestów i segmentów, potwierdzenie dzierżawy, przeniesienie do `encoded/<id>/stream/`, w jednej transakcji `ready` + zastąpienie poprzedniego gotowego + `AssetReady`. Job na assecie `encoded` tylko pakuje.

**Tech Stack:** Go 1.26, pgx/sqlc, goose, Shaka Packager v3.9.3 (binarka statyczna), FFmpeg/FFprobe 6.1, chromedp (e2e).

**Spec:** `docs/superpowers/specs/2026-12-22-s4-packaging-design.md` (spike: `docs/spikes/2026-12-22-s0-encoding.md` p. 8–9, `docs/spikes/s0-package.sh`).

## Global Constraints

- Segmenty 6 s, CMAF fMP4, HLS `master.m3u8` + DASH `manifest.mpd` z jednego zestawu segmentów; flagi `--segment_duration 6 --default_language <lang> --generate_static_live_mpd`.
- Język audio = `EncoderConfig.AudioLang` (ISO 639-2, `pol`), w strumieniu audio `language=<lang>`.
- Układ: `encoded/<asset_id>/stream/{master.m3u8,manifest.mpd,v<N>/{init.mp4,<n>.m4s,index.m3u8},audio/...}`; mp4 szczebli i `audio.mp4` zostają w `encoded/<asset_id>/`.
- Kody błędów: `packaging`, `stream_check` (oba ponawialne, poza `Permanent`).
- Stany assetu: `uploaded` → `encoded` → `ready`; `superseded` z każdego; najwyżej jedno `ready` na tytuł.
- Kolejność blokad: assety tytułu (`ORDER BY id FOR UPDATE`), potem job.
- Packager uruchamiany jak FFmpeg: niski priorytet, ginie z encoderem, SIGTERM przy anulowaniu, ogon stderr 4 KB.
- Testy z prawdziwym packagerem: `t.Skip`, gdy `packager` nie w PATH; w CI binarka jest.
- Konfiguracja: `encoder_packager` / `VOD_ENCODER_PACKAGER`, domyślnie `packager`.
- Wdrożenie: zatrzymać encoder przed `migrate`.
- Teksty panelu pl/en, w stylu istniejących `titles.recording_*`.

## Review Focus

1. Nowe wgranie w trakcie pakowania nowego, gdy stare jest `ready` (wyścig `Insert` z zapisem `ready`): bez zakleszczenia ani dwóch `ready`; nowsze wgranie wygrywa, stare gotowe zostaje do końca. Test: T3 `TestJobs_ReadyRacesInsert`.
2. Asset `encoded`, ale plików mp4 brak na dysku (ręczne usunięcie, przywrócona baza): job koduje od nowa z oryginału, zamiast kończyć się w kółko błędem pakowania. Test: T4 `TestEncoder_EncodedWithoutFilesReencodes`.
3. Źródło bez audio: strumień bez audio, walidacja nie wymaga audio. Testy: T1 `TestPackageArgs` (no audio), T2 `TestCheckStream_NoAudio`, T1 adapter `TestTools_PackageNoAudio`.
4. Zastąpienie między `encoded` a `ready` (wgranie w trakcie pakowania): job `cancelled`, strumień usunięty, poprzednie `ready` nietknięte. Test: T3 `TestJobs_ReadyOnSupersededCancels`, T4 `TestEncoder_SupersededAtReadyDiscardsStream`.
5. Przerwanie (shutdown, stall, utrata dzierżawy) w trakcie pakowania: przy następnym wzięciu tylko pakowanie, bez encodingu. Test: T4 `TestEncoder_ReleasedDuringPackagingRepackagesOnly`.

---

### Task 1: Shaka Packager — argumenty, adapter, dystrybucja

**Files:**
- Modify: `internal/media/domain/encoding.go` (+ `PackageInput`, `PackageArgs`, `StreamDir`, kody)
- Modify: `internal/media/domain/encoding_test.go`
- Modify: `internal/media/app/encoder.go` (port `Tools`: `Package`, `Duration`)
- Modify: `internal/media/adapters/ffmpeg/ffmpeg.go`, `ffmpeg_test.go` (packager obok ffmpeg/ffprobe)
- Modify: `internal/platform/config/config.go` (+ test), `deploy/config.example.yaml`
- Modify: `cmd/vod/encoder.go` (`ffmpeg.New(..., packager)`, doctor), `deploy/docker/Dockerfile`, `.github/workflows/ci.yml`

**Interfaces:**
- Produces (domain):
  - `const StreamDir = "stream"`, `CodePackaging = "packaging"`, `CodeStreamCheck = "stream_check"`
  - `type PackageInput struct { InDir, OutDir, Lang string; Rungs []Rendition; HasAudio bool }`
  - `func PackageArgs(in PackageInput) []string` — argumenty packagera bez nazwy programu
- Produces (app, port `Tools`):
  - `Package(ctx context.Context, args []string) (stderrTail string, err error)`
  - `Duration(ctx context.Context, path string) (int64, error)` — długość formatu w ms dowolnego pliku (także `audio.mp4`)
- Produces (adapter): `ffmpeg.New(ffmpegPath, ffprobePath, packagerPath string) (*Tools, error)` (sprawdza `packager --version`), `(*Tools).PackagerVersion(ctx) string`
- Produces (config): `Config.EncoderPackager string`

- [ ] **Step 1: test domeny `TestPackageArgs`**: dla `Rungs` 1080/360 i audio zawiera `in=/in/v1080.mp4,stream=video,init_segment=/out/v1080/init.mp4,segment_template=/out/v1080/$Number$.m4s,playlist_name=v1080/index.m3u8` (z `InDir=/in`, `OutDir=/out`), strumień audio `...,hls_group_id=audio,hls_name=main,language=pol`, sekwencje `--segment_duration 6`, `--default_language pol`, `--generate_static_live_mpd`, `--hls_master_playlist_output /out/master.m3u8`, `--mpd_output /out/manifest.mpd`; bez audio: żadnego `stream=audio`. `CodePackaging`, `CodeStreamCheck` nie są `Permanent`.
- [ ] **Step 2:** `go test ./internal/media/domain/` → FAIL (undefined).
- [ ] **Step 3:** zaimplementować `PackageArgs` i stałe.
- [ ] **Step 4:** PASS.
- [ ] **Step 5: testy adaptera** (skip bez `packager` w PATH): `TestTools_PackageProducesStream` — `source(t, 7)` zakodowany `EncodeArgs` (veryfast) do katalogu, `Package(PackageArgs(...))` → istnieją `master.m3u8`, `manifest.mpd`, `v360/init.mp4`, `v360/1.m4s`, `audio/index.m3u8`; `TestTools_PackageNoAudio` (źródło bez audio: brak `audio/`); `TestTools_PackageFailureReturnsTail` (wejście nieistniejące → błąd z niepustym ogonem); `TestTools_DurationOfAudio` (`audio.mp4` ~7000 ms ±200); `TestNew_MissingPackager`. Packager startuje przez `startLowPriority` (jak `Run`).
- [ ] **Step 6:** FAIL, zaimplementować, PASS. Lokalnie: binarka z `docker cp` z `google/shaka-packager:latest` do `$PATH` sesji albo pobrana z wydania (krok 8).
- [ ] **Step 7: konfiguracja**: test w `config_test.go` (domyślne `packager`, `VOD_ENCODER_PACKAGER` nadpisuje); `deploy/config.example.yaml` z komentarzem po polsku; `cmd/vod/encoder.go` przekazuje ścieżkę; `encoderCheck` w doctor raportuje wersję packagera.
- [ ] **Step 8: dystrybucja**: Dockerfile stage `encoder`: `ADD --checksum=sha256:<suma> https://github.com/shaka-project/shaka-packager/releases/download/v3.9.3/packager-linux-x64 /usr/local/bin/packager` + `chmod 0755`; sumę policzyć z pobranego pliku i sprawdzić, że `packager --version` w obrazie daje v3.9.3. CI: krok pobrania tej samej binarki z `sha256sum -c`. Test `TestDeploy_EncoderService` rozszerzyć o asercję, że Dockerfile stage `encoder` zawiera `packager-linux-x64` z `--checksum=sha256:`.
- [ ] **Step 9:** `make check` → exit 0. Commit `feat(media): [S4] Shaka Packager: args, adapter, image`.

### Task 2: Walidacja strumienia (domena)

**Files:**
- Create: `internal/media/domain/stream.go`, `stream_test.go`, `testdata/stream/` (prawdziwy wynik packagera z T1 dla 7 s źródła 640×360 z audio: tylko manifesty i playlisty, segmenty w teście jako pliki 1-bajtowe w `fstest.MapFS`)

**Interfaces:**
- Produces:
  - `type StreamWant struct { Renditions []Rendition; HasAudio bool; VideoMS, AudioMS int64 }`
  - `type StreamFiles struct { Name, Init, First, Last string }` — ścieżki względne w `fsys`, do sprawdzenia FFprobe
  - `func CheckStream(fsys fs.FS, want StreamWant) ([]StreamFiles, error)`; błąd to `*Rejection{Code: CodeStreamCheck, Detail: "<plik>: <co>"}`

- [ ] **Step 1: testy** `TestCheckStream_OK` (fixture → 2 wpisy: `v360`, `audio`, `First`=`v360/1.m4s`, `Last`= ostatni z playlisty); `TestCheckStream_Fails` z przypadkami, każdy oczekuje `CodeStreamCheck` i nazwy pliku w `Detail`: brak `master.m3u8`; brak segmentu z playlisty; pusty segment; brak `init.mp4`; brak `#EXT-X-ENDLIST`; suma `#EXTINF` 7 s przy `VideoMS: 12_000`; liczba wariantów ≠ liczba renditions; `manifest.mpd` nie-XML; `Representation` o wymiarach innych niż rendition; audio w `want`, a brak `#EXT-X-MEDIA TYPE=AUDIO`; `TestCheckStream_NoAudio` (fixture bez audio, `HasAudio: false` → OK; z `HasAudio: true` → błąd).
- [ ] **Step 2:** FAIL.
- [ ] **Step 3:** zaimplementować: HLS linia po linii (`#EXT-X-STREAM-INF` + następna linia URI, `#EXT-X-MEDIA:TYPE=AUDIO,...URI="..."`, `#EXT-X-MAP:URI="..."`, `#EXTINF:<s>,`), MPD przez `encoding/xml` (`Period/AdaptationSet/Representation@width,height`, liczba `Representation`); tolerancja długości ±1000 ms.
- [ ] **Step 4:** PASS. Commit `feat(media): [S4] stream check`.

### Task 3: Model `ready` (migracja, Postgres)

**Files:**
- Create: `migrations/00007_ready.sql`
- Modify: `internal/media/adapters/postgres/queries/{media,jobs}.sql`, `jobs.go`, `postgres.go`, `jobs_test.go`, `postgres_test.go`; `make sqlc`
- Modify: `internal/media/domain/asset.go` (`StateReady`), `internal/media/app/encoder.go`, `service.go` (porty)

**Interfaces:**
- Consumes: T1 kody.
- Produces (app, `JobStore` — zamiast dzisiejszego `Succeed`):
  - `MarkEncoded(ctx, jobID, token string, r EncodeResult) (superseded bool, err error)` — asset `encoded` + renditions, job zostaje `running`
  - `Ready(ctx, jobID, token string) (ReadyResult, error)`; `type ReadyResult struct { Superseded bool; Replaced []domain.Asset }` — asset `ready`, job `succeeded`, inne niezastąpione tytułu → `superseded`, zdarzenie `AssetReady`, `EncodingCompleted` jak dziś; asset zastąpiony → job `cancelled`, `Superseded: true`
  - `Claimed.Renditions []domain.Rendition` — wypełnione, gdy asset `encoded`
- Produces (app, `Repository`): `Playing(ctx, titleID string) (*domain.Asset, error)` — `ready` tytułu albo nil
- Produces (postgres): `const EventAssetReady = "AssetReady"`, payload `{asset_id, title_id, replaced_asset_id}` (null bez poprzedniego)

- [ ] **Step 1: testy** (`jobs_test.go`): `TestJobs_MarkEncodedKeepsJobRunning`; `TestJobs_ReadyMarksReadyAndEmits` (AssetReady z `replaced_asset_id: null`, EncodingCompleted 1); `TestJobs_ReadyReplacesPreviousReady` (stare `ready` → `superseded`, `Replaced` = [stare], `replaced_asset_id` = stare); `TestJobs_ReadyOnSupersededCancels`; `TestRepo_InsertOverReadyKeepsIt` (zamiast `TestRepo_InsertSupersedesEncodedAsset` z PR 3: nad `ready` stare zostaje, nad `encoded` zastąpione); `TestJobs_ReadyRacesInsert` (gorutyny: `Ready` dla nowego i `Insert` jeszcze nowszego, 20 powtórzeń: bez błędu zakleszczenia, na końcu ≤1 `ready`, najnowsze nie jest `superseded`); `TestRepo_OneReadyPerTitle` (ręczny drugi `ready` → naruszenie indeksu); `TestJobs_ClaimEncodedCarriesRenditions`; `TestRepo_RetryAllowedOnEncoded`; `TestRepo_Playing`; `TestMigration_BackfillQueuesEncodedAssets` (DownTo 6 / UpTo 7: `encoded` bez aktywnego joba dostaje `queued`; `encoded` z aktywnym — nie; `superseded` — nie).
- [ ] **Step 2: test sweepa oryginałów** (`service_test.go`): `TestService_SweepOriginalsDeletesSuperseded` — oryginał zastąpionego assetu starszy niż `OrphanAge` usunięty; oryginał bieżącego zostaje. Zapytanie `KnownKeys` zwraca tylko klucze assetów nie-`superseded`.
- [ ] **Step 3:** FAIL.
- [ ] **Step 4:** migracja `00007_ready.sql`: CHECK z `ready`; `CREATE UNIQUE INDEX assets_one_ready ON assets (title_id) WHERE state = 'ready'`; backfill (najnowszy niezastąpiony asset tytułu w stanie `encoded`, bez joba `queued`/`running` → `InsertJob`). Down: `ready` → `encoded`, drop index, CHECK bez `ready`. Zapytania: `LockTitleAssets` (`ORDER BY id FOR UPDATE`) używane w `Insert` przed `SupersedeOthers` i w `Ready`; `MarkAssetReady`; `SupersedeOthersForReady` (wszystkie niezastąpione poza `$2`); `Renditions` w `Claim` dla `encoded`; `Retry` dopuszcza `uploaded` i `encoded`.
- [ ] **Step 5:** PASS, `make sqlc` bez różnic po wygenerowaniu. Commit `feat(media): [S4] ready state, AssetReady, one ready per title`.

### Task 4: Encoder — dwa kroki z punktem kontrolnym

**Files:**
- Modify: `internal/media/app/encoder.go`, `encoder_test.go`, `encoder_integration_test.go`
- Modify: `internal/media/adapters/files/work.go`, `work_test.go`

**Interfaces:**
- Consumes: T1 `PackageArgs`, `Tools.Package`, `Tools.Duration`; T2 `CheckStream`; T3 `MarkEncoded`, `Ready`, `Claimed.Renditions`.
- Produces (`WorkFiles`):
  - `EncodedPath(assetID string) (string, error)` — absolutna ścieżka `encoded/<id>`
  - `PublishStream(streamDir, assetID string) error` — `streamDir` z `work/`, zastępuje `encoded/<id>/stream` (stary odsunięty `stream.old-<n>`, nowy na miejsce, stary usunięty)
  - `DeleteOriginal(key string) error` — brak pliku nie jest błędem

- [ ] **Step 1: testy** (fakes jak w PR 3; fake `Package` tworzy pliki strumienia, fake `CheckStream` przez prawdziwą domenę na tych plikach, albo pole `streamErr`):
  - `TestEncoder_UploadedEncodesThenPackages` — wywołania `markEncoded`, `ready`; w `encoded/<id>/` są mp4 i `stream/master.m3u8`; postęp przy pakowaniu 0,99, encoding ≤0,98.
  - `TestEncoder_EncodedPackagesOnly` — `Claimed.Asset.State = encoded`, pliki mp4 w `encoded/<id>/`: `Run` (ffmpeg) nie wołany, `Package` wołany, `ready`.
  - `TestEncoder_EncodedWithoutFilesReencodes` (Review Focus 2).
  - `TestEncoder_PackagingFails` → `fail` z `CodePackaging` i ogonem; mp4 w `encoded/<id>/` zostają; asset nie `ready`.
  - `TestEncoder_StreamCheckFails` → `fail` z `CodeStreamCheck`.
  - `TestEncoder_SupersededAtReadyDiscardsStream` (`Ready` zwraca `Superseded`: `encoded/<id>/` usunięte).
  - `TestEncoder_SupersededAtMarkEncoded` (jak PR 3 superseded: wynik usunięty, bez pakowania).
  - `TestEncoder_ReadyDeletesReplacedFiles` (`Ready` zwraca `Replaced`: jego `encoded/` i oryginał usunięte).
  - `TestEncoder_ReleasedDuringPackagingRepackagesOnly` (Review Focus 5: shutdown w `Package` → `release`; drugi `Step` z tym samym assetem jako `encoded` → bez `Run`).
  - `TestEncoder_LeaseLostBeforeStreamPublish` (potwierdzenie dzierżawy przed `PublishStream` zawodzi → nic nie zapisane, `stream/` nie w `encoded/`).
  - Istniejące testy PR 3 przechodzą na `markEncoded` + `ready`.
- [ ] **Step 2:** FAIL.
- [ ] **Step 3:** zaimplementować w `process`: krok encodingu (jak dziś, z `MarkEncoded` zamiast `Succeed`; `Publish` przed `MarkEncoded`); krok pakowania (`NewWork` świeży katalog, `stream/` w nim, długości z `Output` szczebla najwyższego i `Duration(audio.mp4)`, `Package`, `CheckStream(os.DirFS(stream))`, FFprobe (`Output`) na init+pierwszy i init+ostatni każdego wideo, sklejonych do pliku tymczasowego w katalogu roboczym, wymiary jak rendition), `confirmLease`, `PublishStream`, `Ready` na świeżym budżecie. `touch` przed pakowaniem. Pliki mp4 brakujące przy `encoded` → encoding od początku.
- [ ] **Step 4:** testy `files`: `TestStorage_PublishStreamReplaces`, `TestStorage_PublishStreamRefusesOutsideWork`, `TestStorage_DeleteOriginal`.
- [ ] **Step 5:** test integracyjny (Postgres + ffmpeg + packager, skip bez binarek): wgranie → `Step` → asset `ready`, `stream/master.m3u8` jest, `AssetReady` w outboxie.
- [ ] **Step 6:** PASS, `go test -race -count=3 ./internal/media/app/`. Commit `feat(media): [S4] encoder packages and marks ready`.

### Task 5: Panel

**Files:**
- Modify: `internal/media/app/service.go` (`RecordingStatus.Playing`), `service_test.go`
- Modify: `internal/media/adapters/recordingweb/recordingweb.go`, `_test.go`
- Modify: `internal/catalog/adapters/adminweb/adminweb.go`, `fixtures.go`, `adminweb_test.go`; `web/admin/pages/title_edit.html`; `web/admin/locales/{pl,en}.yaml`; `cmd/vod/media.go`
- Modify: `e2e/encoding_test.go`

**Interfaces:**
- Consumes: T3 `Repository.Playing`.
- Produces: `RecordingStatus.Playing *domain.Asset`; `View.Status` dochodzi `ready`; `View.PlayingSince string` (data wgrania odtwarzanego, `02.01.2006`, gdy odtwarzane ≠ bieżące); `RecordingVM.PlayingSince`.

- [ ] **Step 1: testy** `TestDescribe`: `ready` → jak dzisiejsze `encoded` (Final, miniatura, jakości); `encoded` + job `running` → `running`; `encoded` + job `failed` (`packaging`) → `failed` z `CanRetry`; bieżące `uploaded` w trakcie + `Playing` inne → `PlayingSince` ustawione; `TestService_StatusPlaying`; `TestTitles_RecordingStatuses` o `ready` i zdanie o odtwarzanym poprzednim; e2e: `TestAdminRecordingStatusRefreshes` kończy na `state = 'ready'` (zamiast `encoded`).
- [ ] **Step 2:** FAIL.
- [ ] **Step 3:** zaimplementować; teksty: pl `recording_ready: Gotowe do odtwarzania`, `recording_playing_previous: Widzowie oglądają poprzednie nagranie (wgrane %s).`, `recording_error.packaging: Pakowanie strumienia nie powiodło się.`, `recording_error.stream_check: Strumień jest niekompletny.`; en odpowiednio.
- [ ] **Step 4:** PASS (`go test ./internal/... && go test -tags e2e ./e2e/`). Commit `feat(admin): [S4] ready recording in the panel`.

### Task 6: Dokumentacja i wdrożenie

**Files:**
- Modify: `deploy/README.md`, `deploy/config.example.yaml` (jeśli nie w T1), `/home/karolk/Documents/projects/duperele/teatr_polonia/docs/VOD/ROADMAP.md` (poza repo)

- [ ] **Step 1:** `deploy/README.md`: pakowanie (Shaka Packager v3.9.3 w obrazie; systemd: pobranie binarki i suma), układ `stream/`, mp4 zostają (rozmiar ~2 × drabinka + oryginał), kolejność wdrożenia (stop encoder → `migrate` → nowy encoder), kody `packaging`/`stream_check`, ponawianie samego pakowania.
- [ ] **Step 2:** ROADMAP §S4: stan PR 4 zrobiony (po merge), §S5: notatka o opóźnieniu usuwania plików zastąpionego nagrania przy serwowaniu.
- [ ] **Step 3:** `make check` → exit 0. Commit `docs(media): [S4] packaging deploy notes`.
