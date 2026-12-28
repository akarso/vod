# S4 PR 5: napisy WebVTT i `media:reencode` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Redaktor wgrywa napisy PL/EN do nagrania; trafiają do strumienia HLS/DASH przez szybkie przepakowanie; operator ma `vod media:reencode`.

**Architecture:** Napisy w Postgresie (`asset_subtitles`, licznik `assets.subtitles_rev`). Zmiana napisów kolejkuje job `repack` (pierwszeństwo w kolejce). Encoder przy pakowaniu czyta napisy z rev, dokłada ścieżki tekstowe Shaki, sprawdza je w `CheckStream`, a `Ready(rev)` kolejkuje kolejny repack, gdy napisy zmieniły się w trakcie. Reencode to nowe nagranie z twardego linku oryginału, wstawione z kopią napisów w jednej transakcji.

**Tech Stack:** Go 1.26, chi, pgx/v5, sqlc v1.30.0 (`make sqlc`), goose (embedded `migrations/`), Shaka Packager v3.9.3, testcontainers, html/template + Alpine (panel).

**Spec:** `docs/superpowers/specs/2026-12-22-s4-subtitles-design.md`

## Global Constraints

- Hexagonal: parsowanie napisów, argumenty packagera, `CheckStream` w `internal/media/domain` bez I/O; orkiestracja w `internal/media/app`; adaptery Postgres/pliki/HTTP.
- Test najpierw (RED→GREEN) dla każdej zmiany; test z prawdziwym packagerem pomijany bez binarki (`export PATH=/tmp/claude-1000/s/413722762737/scratchpad/bin:$PATH` lokalnie).
- Plik napisów ≤ 1 MB (`1 << 20`), UTF-8, BOM usuwany, LF; WebVTT albo SRT (konwersja).
- Ostatni napis ≤ długość nagrania + 1 s.
- Napisy nie są domyślnie włączone: `--default_text_language zxx` (sprawdzone na v3.9.3: oba `DEFAULT=NO`, audio dalej `DEFAULT=YES`).
- Ścieżka tekstowa: katalog `text-<lang>`, `hls_group_id=text`, `hls_name` z `SubtitleName`, `language=` kod ISO 639-2.
- Job `repack` ma pierwszeństwo w `ClaimJob`; trwającego joba nic nie przerywa.
- Komunikaty panelu pl/en; PR opis po polsku według szablonu; commity kończą się `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- `make check` zielone na końcu (vet, golangci-lint v2.5.0, testy, e2e, build, vendor-check, theme:check).

## Review Focus

1. Zmiana napisów w trakcie pakowania (rev 1 → 2 między `Subtitles` a `Ready`): nowy job `repack` w tej samej transakcji, nic nie zgubione. Test: Task 4 `TestJobs_ReadyRequeuesOnSubtitlesChange`.
2. Nowe nagranie staje się `ready`, a stare (odtwarzane) ma w kolejce repack: repack anulowany, encoder nie pakuje usuniętych plików. Test: Task 4 `TestJobs_ReadyCancelsRepackOfReplaced`.
3. SRT z BOM, CRLF i znakami spoza UTF-8 (Windows-1250): BOM/CRLF przyjęte, cp1250 odrzucony kodem `encoding` z linią. Test: Task 1 `TestParseSubtitles_SRTWithBOMAndCRLF`, `TestParseSubtitles_NotUTF8`.
4. Napisy dłuższe od nagrania wgrane przed przetworzeniem (długość nieznana): pakowanie odrzuca (`stream_check`), widzowie zostają przy starym strumieniu. Test: Task 2 `TestCheckStream_SubtitlesPastVideo`, Task 5 `TestEncoder_RepackRejectsLongSubtitles`.
5. Reencode a sweep oryginałów: nowy link ma świeży czas, `SweepOriginals` go nie usuwa przed `Insert`. Test: Task 8 `TestStorage_LinkFreshModTime`.

---

### Task 1: Napisy w domenie: parsowanie, SRT, nazwy języków

**Files:**
- Create: `internal/media/domain/subtitles.go`, `internal/media/domain/subtitles_test.go`
- Modify: `internal/media/domain/encoding.go` (`LangCode`)

**Interfaces:**
- Produces:
  ```go
  const MaxSubtitleBytes = 1 << 20
  // Subtitle error codes (panel: titles.subtitles_error.<code>)
  const (SubTooLarge = "too_large"; SubEncoding = "encoding"; SubHeader = "header"; SubTiming = "timing"
         SubOrder = "order"; SubEmptyText = "empty_text"; SubNoCues = "no_cues"; SubTooLong = "too_long")
  type SubtitleError struct{ Code string; Line int } // Line 0: the whole file
  func (e *SubtitleError) Error() string
  type ParsedSubtitles struct{ Body string; Cues int; LastEndMS int64; LastLine int }
  func ParseSubtitles(data []byte) (ParsedSubtitles, error)        // *SubtitleError on a bad file
  func (p ParsedSubtitles) Fits(durationMS int64) error            // nil when durationMS == 0 or LastEndMS <= durationMS+1000; else SubTooLong at LastLine
  type Subtitle struct{ Lang string; Body string; LastEndMS int64 } // for packaging
  type SubtitleInfo struct{ Lang string; Cues int; UpdatedAt time.Time }
  func SubtitleName(lang string) string // "pl" → "Polski", "en" → "English", else lang
  func LangCode(locale string) string   // "en" → "eng", else "pol"; AudioLang calls it
  ```

- [ ] **Step 1: Write the failing tests** in `subtitles_test.go`:
  - `TestParseSubtitles_WebVTT`: `"WEBVTT\n\n00:00:01.000 --> 00:00:03.000 align:center\nZażółć\n\nNOTE x\n\n01:02.500 --> 01:04.000\nDruga\n"` → `Cues 2`, `LastEndMS 64000`, `Body` starts with `"WEBVTT\n"`, keeps `align:center` and `NOTE x`.
  - `TestParseSubtitles_SRTWithBOMAndCRLF`: `"﻿1\r\n00:00:01,000 --> 00:00:03,000\r\nRaz\r\n\r\n2\r\n00:00:04,000 --> 00:00:05,500\r\nDwa\r\n"` → `Body == "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nRaz\n\n00:00:04.000 --> 00:00:05.500\nDwa\n"`, `Cues 2`, `LastEndMS 5500`.
  - `TestParseSubtitles_NotUTF8`: `"WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n\xb3\xf3d\xbc\n"` → `&SubtitleError{Code: SubEncoding, Line: 4}`.
  - `TestParseSubtitles_Errors` (table): no header and not SRT → `SubHeader` line 1; `"00:00:0x.000 --> …"` at line 3 → `SubTiming` 3; end ≤ start → `SubOrder`; timing then blank → `SubEmptyText`; header only → `SubNoCues` 0; `len > MaxSubtitleBytes` → `SubTooLarge` 0.
  - `TestParsedSubtitles_Fits`: LastEndMS 61000 fits 60000, 61001 does not (`SubTooLong`, `Line == LastLine`), duration 0 always fits.
  - `TestSubtitleName`, `TestLangCode`.

- [ ] **Step 2: Run** `go test ./internal/media/domain/ -run 'Subtitle|LangCode'` — Expected: FAIL (undefined).

- [ ] **Step 3: Implement** `subtitles.go`. Line-based scanner after BOM strip and `\r\n`/`\r` → `\n`; `utf8.Valid` checked per line (first bad line is the error line). SRT detected when the first non-blank line is an integer and the next one a timing line with commas; output drops the numbers, replaces `,` with `.` in timings, prepends `WEBVTT\n\n`. Timing `(hh:)?mm:ss.mmm --> (hh:)?mm:ss.mmm( settings)?`. Body is the normalised WebVTT, ending with `\n`.

- [ ] **Step 4: Run** the same command — Expected: PASS. Then `go test ./internal/media/domain/` — PASS.

- [ ] **Step 5: Commit** `feat(media): [S4] parsowanie napisów WebVTT i SRT`.

### Task 2: Ścieżki tekstowe w packagerze i w `CheckStream`

**Files:**
- Modify: `internal/media/domain/encoding.go` (`PackageInput`, `PackageArgs`), `internal/media/domain/stream.go`, `internal/media/domain/stream_test.go`, `internal/media/domain/encoding_test.go`
- Create: `internal/media/domain/testdata/stream/subs/` (master, mpd, playlists from a real run)

**Interfaces:**
- Consumes: `SubtitleName`, `LangCode` (Task 1).
- Produces:
  ```go
  type TextTrack struct{ Lang string /*pl*/; File string /*absolute .vtt*/ }
  // PackageInput gains: Subtitles []TextTrack
  type TextWant struct{ Lang string; LastEndMS int64 }
  // StreamWant gains: Subtitles []TextWant
  func TextDir(lang string) string // "text-" + lang
  ```

- [ ] **Step 1: Make the fixture.** In a scratch dir run Shaka v3.9.3 on a 7 s 640x360 clip with audio (like `testdata/stream/av`) plus two text streams from `pl.vtt`/`en.vtt` with cues `00:00:01.000 --> 00:00:03.000` and `00:00:07.500 --> 00:00:09.000`, using exactly `PackageArgs`' flags plus `--default_text_language zxx`. Copy only `master.m3u8`, `manifest.mpd` and every `index.m3u8` into `testdata/stream/subs/`. Extend `streamFS` to add `1.vtt`, `2.vtt` stand-ins in `text-*` dirs (the header comment names the new fixture).

- [ ] **Step 2: Write the failing tests:**
  - `TestPackageArgs_Subtitles`: with `Subtitles: []TextTrack{{"pl", "/w/sub-pl.vtt"}, {"en", "/w/sub-en.vtt"}}` the args contain `in=/w/sub-pl.vtt,stream=text,segment_template=<out>/text-pl/$Number$.vtt,playlist_name=text-pl/index.m3u8,hls_group_id=text,hls_name=Polski,language=pol`, the en one with `English`/`eng`, and `--default_text_language zxx`; without subtitles the args equal today's (existing test unchanged).
  - `TestCheckStream_Subtitles`: fixture `subs`, `want360` + `Subtitles: {{"pl", 9000}, {"en", 9000}}` → OK, returns only the video and audio `StreamFiles` (2 entries).
  - `TestCheckStream_SubtitlesFails` (table, mutating the MapFS): missing `SUBTITLES` entry for en; text playlist without `#EXT-X-ENDLIST`; missing `text-pl/2.vtt`; empty `text-pl/1.vtt`; MPD text representation with a different segment count; want `LastEndMS 13000` (text lasts 12 s < last cue); text present but `want.Subtitles` empty ("subtitles not asked for").
  - `TestCheckStream_SubtitlesPastVideo`: `LastEndMS 8001` with `VideoMS 7000` → `CodeStreamCheck`, detail names `text-pl`.

- [ ] **Step 3: Run** `go test ./internal/media/domain/ -run 'PackageArgs|CheckStream'` — Expected: FAIL.

- [ ] **Step 4: Implement.** `PackageArgs` appends one text stream per track and, when any, `--default_text_language zxx`. `readMaster` also returns subtitle entries `URI → LANGUAGE` for `TYPE=SUBTITLES`. `CheckStream`: master entry `text-<lang>/index.m3u8` with `LANGUAGE == lang` per wanted track and none extra; MPD representation count is video + audio + text; per track `checkTextPlaylist` (no `#EXT-X-MAP`, segments exist and are non-empty, `#EXT-X-ENDLIST`, total ≥ `LastEndMS` and ≤ `max(VideoMS, LastEndMS) + 6000 + streamSlackMS`), MPD rep `text-<lang>` with the same segment count; `LastEndMS > VideoMS + streamSlackMS` → `bad("text-<lang>/index.m3u8", "last cue at … ms, the video … ms")`. Text tracks are not in the returned `StreamFiles`.

- [ ] **Step 5: Run** `go test ./internal/media/domain/` — Expected: PASS.

- [ ] **Step 6: Commit** `feat(media): [S4] ścieżki napisów w strumieniu i ich sprawdzenie`.

### Task 3: Migracja 8 i przechowywanie napisów w Postgresie

**Files:**
- Create: `migrations/00008_subtitles.sql`, `internal/media/adapters/postgres/subtitles.go`, `internal/media/adapters/postgres/subtitles_test.go`
- Modify: `internal/media/adapters/postgres/queries/media.sql`, `queries/jobs.sql`, `jobs.go` (`InsertJob` callers pass `Kind`), regenerate `gen/` with `make sqlc`

**Interfaces:**
- Consumes: `domain.ParsedSubtitles`, `domain.SubtitleInfo`, `domain.Subtitle` (Task 1).
- Produces (methods on `*Repo`):
  ```go
  func (r *Repo) SetSubtitle(ctx context.Context, assetID, lang string, p domain.ParsedSubtitles, by string) error
  func (r *Repo) DeleteSubtitle(ctx context.Context, assetID, lang string) error
  // CopySubtitles copies every language from the newest older asset of the title that has any; 0 when none.
  func (r *Repo) CopySubtitles(ctx context.Context, toAssetID, by string) (int, error)
  func (r *Repo) Subtitles(ctx context.Context, assetID string) ([]domain.SubtitleInfo, error) // by lang
  func (r *Repo) HasOlderSubtitles(ctx context.Context, assetID string) (bool, error)
  ```
  All writes: one transaction, `LockAsset`; unknown or `superseded` asset → `domain.ErrJobState`; `subtitles_rev = subtitles_rev + 1`; asset `ready` → `InsertJob(kind 'repack')` (its `ON CONFLICT` leaves an active job alone). Delete of a missing language changes nothing (no rev bump, no job).
  `jobKindRepack = "repack"`, `jobKindEncode = "encode"` constants in `jobs.go`.

- [ ] **Step 1: Write the migration.** Up: `CREATE TABLE asset_subtitles (asset_id uuid NOT NULL REFERENCES assets (id) ON DELETE CASCADE, lang text NOT NULL, body text NOT NULL, cues int NOT NULL, last_end_ms bigint NOT NULL, uploaded_by uuid NULL, updated_at timestamptz NOT NULL, PRIMARY KEY (asset_id, lang))`; `ALTER TABLE assets ADD COLUMN subtitles_rev int NOT NULL DEFAULT 0`; `ALTER TABLE encoding_jobs ADD COLUMN kind text NOT NULL DEFAULT 'encode' CHECK (kind IN ('encode', 'repack'))`. Down: drop all three.

- [ ] **Step 2: Queries.** `InsertJob` gains `kind` (`sqlc.arg(kind)`); `ClaimJob` orders `ORDER BY (q.kind = 'repack') DESC, q.created_at, q.id`. New: `UpsertSubtitle`, `DeleteSubtitle :execrows`, `BumpSubtitlesRev`, `ListSubtitleInfo`, `SubtitleBodies` (lang, body, last_end_ms), `SubtitlesRev :one`, `OlderWithSubtitles :many` (`SELECT a.id FROM assets a JOIN assets t ON t.id = $1 WHERE a.title_id = t.title_id AND (a.created_at, a.id) < (t.created_at, t.id) AND EXISTS (SELECT 1 FROM asset_subtitles s WHERE s.asset_id = a.id) ORDER BY a.created_at DESC, a.id DESC LIMIT 1`), `CopySubtitlesFrom` (`INSERT … SELECT … ON CONFLICT (asset_id, lang) DO UPDATE`). Run `make sqlc`; existing `InsertJob` calls pass `Kind: jobKindEncode` (Retry decides in Task 4).

- [ ] **Step 3: Write the failing tests** (`subtitles_test.go`, `testdb.New(t)`):
  - `TestRepo_SetSubtitleOnReadyQueuesRepack`: ready asset, no job → after `SetSubtitle` one queued job with `kind = 'repack'`, `subtitles_rev = 1`, `Subtitles` lists `{pl, 2, …}`.
  - `TestRepo_SetSubtitleWithActiveJobQueuesNothing`: asset with a running job → still one job, rev 1.
  - `TestRepo_SetSubtitleOnUploadedQueuesNothing`: uploaded asset whose job failed → no new job.
  - `TestRepo_SubtitleOnSupersededRefused`: `ErrJobState`, nothing stored.
  - `TestRepo_ReplaceAndDeleteSubtitle`: second `SetSubtitle` same lang replaces body (rev 2); `DeleteSubtitle` removes (rev 3); deleting again changes nothing (rev 3).
  - `TestRepo_CopySubtitlesFromOlder`: older superseded asset with pl+en, newer one without → `CopySubtitles` returns 2, bodies equal; `HasOlderSubtitles` true before, and false for the oldest asset.
  - `TestJobs_ClaimPrefersRepack`: an older queued encode and a newer queued repack → `Claim` returns the repack.
  - `TestMigration_SubtitlesDown`: goose down-to 7 and up again succeeds on a DB with subtitles (pattern of `TestMigration_BackfillQueuesEncodedAssets`).

- [ ] **Step 4: Run** `go test ./internal/media/adapters/postgres/ -run 'Subtitle|ClaimPrefersRepack|SubtitlesDown'` — Expected: FAIL.

- [ ] **Step 5: Implement** `subtitles.go`.

- [ ] **Step 6: Run** `go test ./internal/media/adapters/postgres/` — Expected: PASS (all existing tests too).

- [ ] **Step 7: Commit** `feat(media): [S4] napisy nagrań w bazie i kolejka przepakowania`.

### Task 4: Kolejka: przepakowanie gotowego nagrania, `Ready(rev)`, Ponów

**Files:**
- Modify: `internal/media/app/encoder.go` (`JobStore`), `internal/media/adapters/postgres/jobs.go`, `queries/jobs.sql`, `internal/media/adapters/postgres/ready_test.go`, `internal/media/app/encoder_test.go` / `encoder_pack_test.go` (fake store gets the new methods)

**Interfaces:**
- Consumes: `jobKindRepack`, `SubtitleBodies`, `SubtitlesRev` (Task 3).
- Produces:
  ```go
  // JobStore gains:
  Subtitles(ctx context.Context, jobID, token string) (subs []domain.Subtitle, rev int, err error) // ErrLeaseLost when not held; rows and rev read under FOR SHARE on the asset
  // and Ready becomes:
  Ready(ctx context.Context, jobID, token string, subtitlesRev int) (ReadyResult, error)
  ```
  `Claim` loads `Renditions` for `encoded` and `ready`. `Ready` on a `ready` asset: `FinishJob succeeded`, `EncodingCompleted`, no supersede, no `AssetReady`, empty `Replaced`. `Ready` on `encoded`: as today, plus `CancelQueuedJobs`/`RequestCancelRunning` (with `EncodingFailed cancelled` events, like `enqueue`) for the replaced assets. Either way, when `subtitles_rev` (read after `LockAsset`) ≠ `subtitlesRev`: `InsertJob(kind 'repack')` in the same transaction. `Repo.Retry` also allows `ready` when the latest job is failed or cancelled, with kind `repack`; `encoded`/`uploaded` keep kind `encode`.

- [ ] **Step 1: Write the failing tests** in `ready_test.go`:
  - `TestJobs_RepackOfReadyKeepsItReady`: ready asset + queued repack; Claim → `Renditions` non-empty; `Ready(…, 0)` → asset still ready, job succeeded, no `AssetReady` in `domain_events`, one `EncodingCompleted`.
  - `TestJobs_ReadyRequeuesOnSubtitlesChange`: claim, `Subtitles` → rev 0, then `SetSubtitle` (rev 1), then `Ready(…, 0)` → job succeeded and a new queued `repack`; `Ready` with the matching rev queues nothing.
  - `TestJobs_ReadyCancelsRepackOfReplaced`: title with ready A (queued repack) and encoded B (running job); `Ready` for B → A superseded, A's repack cancelled with an `EncodingFailed` event.
  - `TestJobs_SubtitlesReturnsBodiesAndRev`: two languages → both, sorted by lang, with `LastEndMS`; wrong token → `ErrLeaseLost`.
  - `TestRepo_RetryRepackOfReady`: ready asset whose repack failed → `Retry` queues `kind 'repack'`; with a succeeded latest job → `ErrJobState`.

- [ ] **Step 2: Run** `go test ./internal/media/adapters/postgres/ -run 'Repack|Requeues|SubtitlesReturns|RetryRepack'` — Expected: FAIL (compile: new signature).

- [ ] **Step 3: Implement** in `jobs.go`; update the app fakes and the encoder's `Ready` call (pass `0` until Task 5) so everything compiles.

- [ ] **Step 4: Run** `go test ./internal/media/...` — Expected: PASS.

- [ ] **Step 5: Commit** `feat(media): [S4] przepakowanie gotowego nagrania bez zmiany stanu`.

### Task 5: Encoder pakuje napisy

**Files:**
- Modify: `internal/media/app/encoder.go` (`process`, `haveEncoding`, `pack`), `encoder_pack_test.go`, `encoder_integration_test.go`

**Interfaces:**
- Consumes: `JobStore.Subtitles`, `Ready(…, rev)` (Task 4); `TextTrack`, `TextWant`, `TextDir` (Task 2).
- Produces: nothing new for later tasks.

Behaviour: `haveEncoding` accepts `ready` like `encoded`. A `ready` asset whose mp4s are missing does not encode: the job fails `CodePackaging` with detail `"encoded files missing; run vod media:reencode"`. `pack` calls `Subtitles` first (lease lost → stop like other lease errors), writes `sub-<lang>.vtt` into the work dir (next to `stream/`, so it never lands in `stream/`), passes them to `PackageArgs` and `StreamWant.Subtitles`, and hands `rev` to `Ready`.

- [ ] **Step 1: Write the failing tests** (`encoder_pack_test.go`, fake packager `writeStream` extended to write `text-<lang>` playlists/segments and master/MPD entries from its args):
  - `TestEncoder_PacksSubtitles`: store returns `pl` body → packager args contain the `text-pl` stream with `in=<work>/sub-pl.vtt`; that file holds the body; `Ready` got the store's rev (e.g. 3).
  - `TestEncoder_RepackOfReadyDoesNotEncode`: claimed asset `ready` with files present → no ffmpeg run, `PublishStream` called, `Ready` called.
  - `TestEncoder_RepackMissingFilesFails`: `ready`, mp4s missing → `Fail(CodePackaging, …"media:reencode")`, no ffmpeg run, `PublishStream` not called.
  - `TestEncoder_RepackRejectsLongSubtitles`: `LastEndMS` 2 s past the video → `Fail(CodeStreamCheck, …text-pl…)`, `PublishStream` not called.
- [ ] **Step 2: Write the failing integration test** `TestEncoderIntegration_Subtitles` (real ffmpeg + packager, skipped without them): asset with `pl` subtitles → `stream/master.m3u8` has `TYPE=SUBTITLES` with `DEFAULT=NO`, `stream/text-pl/1.vtt` contains the first cue's text.

- [ ] **Step 3: Run** `go test ./internal/media/app/ -run 'Subtitles|Repack'` — Expected: FAIL.

- [ ] **Step 4: Implement** in `encoder.go`.

- [ ] **Step 5: Run** `go test ./internal/media/app/` (with the packager on PATH) — Expected: PASS, integration test not skipped.

- [ ] **Step 6: Commit** `feat(media): [S4] encoder dokłada napisy do strumienia`.

### Task 6: Serwis: napisy na najnowszym albo odtwarzanym nagraniu

**Files:**
- Modify: `internal/media/app/service.go`, `internal/media/app/service_test.go`

**Interfaces:**
- Consumes: Repo methods of Task 3 (added to `Repository`).
- Produces:
  ```go
  func (s *Service) WithSubtitleLangs(langs []string) *Service // the theme's locales; set by serve
  func (s *Service) UploadSubtitles(ctx context.Context, titleID, assetID, lang string, data []byte, by string) error
  func (s *Service) DeleteSubtitles(ctx context.Context, titleID, assetID, lang string) error
  func (s *Service) CopySubtitles(ctx context.Context, titleID, assetID, by string) error
  var ErrSubtitleLang = errors.New("media: subtitle language not offered")
  // RecordingStatus gains:
  Subtitles        []domain.SubtitleInfo // of Asset
  PlayingSubtitles []domain.SubtitleInfo // of Playing, when it is not Asset
  CanCopy          bool                  // Asset has none, an older asset has some
  CanCopyPlaying   bool                  // the same for Playing, when it is not Asset
  ```
  `assetID` must be the title's `Current` or `Playing` asset, else `domain.ErrJobState`. `lang` must be in the langs, else `ErrSubtitleLang`. Upload: `domain.ParseSubtitles`, then `Fits(asset.DurationMS)`; a `*domain.SubtitleError` is returned unchanged. Copy with nothing to copy: `domain.ErrJobState`.

- [ ] **Step 1: Write the failing tests** (fake repo as in `service_test.go`): `TestService_UploadSubtitlesToCurrent`, `TestService_UploadSubtitlesToPlaying` (current ≠ playing, both allowed), `TestService_UploadSubtitlesOtherAssetRefused` (a superseded id of the title → `ErrJobState`), `TestService_UploadSubtitlesBadLang` (`de` → `ErrSubtitleLang`), `TestService_UploadSubtitlesTooLong` (encoded asset 60 s, cue to 62 s → `*SubtitleError{Code: SubTooLong}`), `TestService_StatusSubtitles` (fields filled, `CanCopy` true when current has none and an older one has).

- [ ] **Step 2: Run** `go test ./internal/media/app/ -run 'Subtitles'` — Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run** `go test ./internal/media/app/` — Expected: PASS.

- [ ] **Step 5: Commit** `feat(media): [S4] napisy w serwisie nagrań`.

### Task 7: Panel: status przepakowania i sekcja napisów

**Files:**
- Modify: `internal/media/adapters/recordingweb/recordingweb.go`, `recordingweb_test.go`, `internal/catalog/adapters/adminweb/adminweb.go` (`RecordingVM`, flash keys, `sub_err`), `fixtures.go`, `adminweb_test.go`, `web/admin/pages/title_edit.html`, `web/admin/locales/{pl,en}.yaml`, `cmd/vod/media.go`, `cmd/vod/media_test.go`, the serve wiring that builds `media` (pass `engine.Locales()` to `WithSubtitleLangs`)

**Interfaces:**
- Consumes: Task 6 service methods and `RecordingStatus` fields.
- Produces:
  - Routes (behind `SameOrigin`): `POST /titles/{id}/recording/{asset}/subtitles` (multipart `lang`, `file`; body capped with `http.MaxBytesReader` at `MaxSubtitleBytes + 64<<10`), `POST /titles/{id}/recording/{asset}/subtitles/{lang}/delete`, `POST /titles/{id}/recording/{asset}/subtitles/copy`. Success → `/admin/titles/{id}?ok=subtitles_saved|subtitles_deleted|subtitles_copied#subtitles`; `*SubtitleError` → `?sub_err=<code>&sub_line=<n>#subtitles`; too large body → `sub_err=too_large`; `ErrJobState`/`ErrSubtitleLang` → plain redirect.
  - `View` gains `Repacking bool`, `RepackFailed bool`. Asset `ready` + active job → `Status "repacking"` (not Final, `CanCancel`); `ready` + latest job failed/cancelled → `Status "ready"`, `RepackFailed`, `ErrorCode`/`ErrorDetail`, `CanRetry` (unless permanent).
  - `RecordingVM` gains `AssetID`, `Subtitles []SubtitleVM{Lang, Label, Cues, UpdatedAt}`, `SubtitleLangs []LangVM{Code, Label}`, `CanCopy`, `PlayingAssetID`, `PlayingSubtitles`, `CanCopyPlaying`, `WarnNoSubtitles string` (`"live"`: playing has none and `CanCopyPlaying`; `"pending"`: current ≠ playing, current has none, playing has some), `RepackFailed`, `SubtitleError string` (translated, line filled in by adminweb from `sub_err`/`sub_line`).
- Copy (pl): „Napisy”, „Wgraj napisy”, „Zastąp”, „Usuń”, „Skopiuj napisy z poprzedniego nagrania”, „Sprawdź synchronizację, jeśli nagranie się zmieniło.”, „Aktualizowanie strumienia (napisy)…”, „Nie udało się zaktualizować strumienia; widzowie oglądają poprzednią wersję.”, „Napisy oglądanego nagrania”, „Nowe nagranie nie ma napisów, poprzednie miało.”, „Nowe nagranie nie będzie miało napisów, oglądane ma.”, errors `titles.subtitles_error.<code>` as „Linia %d: …” (line 0: no prefix). Count format: „%d napisów”. English equivalents.

- [ ] **Step 1: Write the failing tests:**
  - `recordingweb_test.go`: `TestDescribe_Repacking`, `TestDescribe_RepackFailed`; `TestUploadSubtitles_Redirects` (ok / `sub_err=timing&sub_line=3` / oversize body → `too_large`); `TestDeleteAndCopySubtitles_Redirect`; cross-origin POST refused (existing `SameOrigin` pattern).
  - `adminweb_test.go`: `TestTitleEdit_SubtitlesSection` (list row „Polski”, „2 napisów”, upload form with `lang` options from the locales, copy button only when `CanCopy`, warning text for `"live"`), `TestTitleEdit_SubtitleErrorFlash` (`?sub_err=timing&sub_line=42` → „Linia 42: …”), `TestTitleEdit_Repacking` (status line, polling `data-active`).
  - `cmd/vod/media_test.go`: mapping of the new `RecordingVM` fields from a `RecordingStatus`.

- [ ] **Step 2: Run** `go test ./internal/media/adapters/recordingweb/ ./internal/catalog/adapters/adminweb/ ./cmd/vod/` — Expected: FAIL.

- [ ] **Step 3: Implement.** Template: section `id="subtitles"` below the recording status, one block for `AssetID` and, when `PlayingAssetID` is set, a second block „Napisy oglądanego nagrania” for it; each block: table of languages with Zastąp (file form per language) and Usuń, an upload form (`<select name="lang">`, `<input type="file" name="file" accept=".vtt,.srt">`), the copy form when allowed. Treat `"repacking"` as active in `$active` so `recording.js` polls and reloads. Update `fixtures.go` so `theme:check`/fixture pages show the new section.

- [ ] **Step 4: Run** the same command, then `make check` — Expected: PASS.

- [ ] **Step 5: Commit** `feat(admin): [S4] napisy w panelu nagrania`.

### Task 8: `vod media:reencode`

**Files:**
- Modify: `internal/media/adapters/files/storage.go`, `storage_test.go`, `internal/media/app/service.go` (`dropSuperseded` extracted from `Finish`, `Reencode`), `service_test.go`, `internal/media/adapters/postgres/postgres.go` (`InsertCopy`, `TitleBySlug`, `PlayingTitles`), `postgres_test.go`, `queries/media.sql`, `cmd/vod/main.go` (command), `cmd/vod/main_test.go`
- Create: `cmd/vod/mediareencode.go`, `cmd/vod/mediareencode_test.go`

**Interfaces:**
- Consumes: `CopySubtitlesFrom` query (Task 3).
- Produces:
  ```go
  // Storage gains:
  Link(ctx context.Context, srcKey, dstKey string) error // hard link inside the root, then mtime = now
  // Repository gains:
  InsertCopy(ctx context.Context, a domain.Asset, subtitlesFrom string) (inserted bool, superseded []domain.Asset, err error) // Insert + copy of subtitlesFrom's subtitles (and rev 1 when any) in the same transaction
  TitleBySlug(ctx context.Context, slug string) (string, error)       // "" when none
  PlayingTitles(ctx context.Context) ([]TitleRef, error)               // titles with a ready asset, by slug
  type TitleRef struct{ ID, Slug string }                              // in app
  // Service gains:
  func (s *Service) Reencode(ctx context.Context, titleID string) (domain.Asset, error)
  var ErrNothingPlaying = errors.New("media: title has no ready recording")
  var ErrBusy           = errors.New("media: a newer recording is still processing")
  ```
  `Reencode`: source = `Playing`; nil → `ErrNothingPlaying`. `Current` ≠ playing and its latest job active → `ErrBusy`. New asset: fresh `UploadID` (uuid), key `OriginalKey(uploadID, ext of source key)`, `OriginalName`/`SizeBytes` of the source, `UploadedBy ""`, state `uploaded`. `Link`, then `InsertCopy(a, source.ID)`, then `dropSuperseded` (shared with `Finish`). Insert failure deletes the new link.
  CLI: `vod media:reencode <slug>` | `vod media:reencode --all`; `needsDB`; empty `storage_dir` → error `"media:reencode needs storage_dir"`. Prints `reencode <slug>: queued <asset id>` or `skip <slug>: <reason>` per title; any error → printed, other titles go on, exit error `"%d titles failed"` at the end.

- [ ] **Step 1: Write the failing tests:**
  - `TestStorage_Link`: link created, same content, source untouched; `TestStorage_LinkFreshModTime`: source mtime set 48 h back → the new key's `List` ModTime is within a second of now; bad key → error.
  - `TestRepo_InsertCopy`: ready A with pl subtitles → `InsertCopy(B, A)`: B uploaded with pl subtitles, rev 1, A still ready, one queued encode job for B.
  - `TestService_ReencodeUsesPlaying`: current failed upload C newer than ready A → new asset from A's key, C superseded and its original deleted; `TestService_ReencodeBusy`; `TestService_ReencodeNothingPlaying`.
  - `mediareencode_test.go`: usage error without args; `--all` over two titles where one is busy → one queued line, one skip line, exit nil; a failing title → exit error after the others ran.

- [ ] **Step 2: Run** `go test ./internal/media/... ./cmd/vod/ -run 'Link|InsertCopy|Reencode'` — Expected: FAIL.

- [ ] **Step 3: Implement** (`os.Root.Link` and `os.Root.Chtimes`).

- [ ] **Step 4: Run** `go test ./internal/media/... ./cmd/vod/` — Expected: PASS.

- [ ] **Step 5: Commit** `feat(media): [S4] komenda media:reencode`.

### Task 9: Dokumentacja i sprawdzenie całości

**Files:**
- Modify: `deploy/README.md`, `/home/karolk/Documents/projects/duperele/teatr_polonia/docs/VOD/ROADMAP.md` (outside the repo, not committed)

- [ ] **Step 1: `deploy/README.md`:** napisy (formaty, limit, przepakowanie w tle, pierwszeństwo w kolejce, trwające kodowanie nie jest przerywane), `media:reencode <slug>|--all` z `docker compose run --rm vod media:reencode <slug>`, że po `--all` kodowania idą jedno po drugim (godziny na tytuł), migracja 8 bez backfillu (rollback `down-to 7`).
- [ ] **Step 2: ROADMAP §S4:** PR 5 zrobiony, S4 zamknięty; opis PR 5 jedną linią.
- [ ] **Step 3: Run** `make check` — Expected: exit 0.
- [ ] **Step 4: Commit** `docs(media): [S4] napisy i media:reencode w instrukcji wdrożenia`.
