# S5 PR 1 — Dostarczanie strumienia i podgląd w panelu: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Redaktor odtwarza w panelu gotowe nagranie tytułu przez nginx, który wydaje pliki strumienia tylko z ważnym, podpisanym, krótkotrwałym linkiem sesji.

**Architecture:** Moduł `playback` (dziś pusty) dostaje sesje (`playback_sessions`), port `MediaURLSigner` z implementacją `securelink` i dwie trasy panelu (start, odnowienie). nginx sprawdza podpis `secure_link` i serwuje `storage_dir/encoded/<asset>/stream/…`. Encoder ustawia jawne tryby plików przed publikacją; `serve` zapisuje plik kontrolny, `vod doctor` sprawdza przez nginx. W panelu Shaka Player 4.16.6 z pluginem schematu, który podmienia i odnawia link.

**Tech Stack:** Go 1.26, chi, pgx/v5, sqlc 1.30.0 (`make sqlc`), goose, nginx 1.29 (`secure_link`), Shaka Player 4.16.6 (zvendorowany, bez npm), testcontainers, chromedp.

**Spec:** `docs/superpowers/specs/2026-12-28-s5-playback-design.md` (zakres PR 1 i sekcje wspólne: ADR-004, sesje, wydawanie i odnawianie, odtwarzacz, sekret, uprawnienia).

## Global Constraints

- Podpis: `sig` = base64url bez paddingu z MD5 napisu `<expires><sid><asset_id><dir> <secret>`; nginx: `secure_link_md5 "$secure_link_expires$sid$asset$dir $vod_stream_secret";` — znak w znak.
- `sid`: 22 znaki base64url z 16 losowych bajtów; `asset_id`: UUID 36 znaków; w PR 1 `dir` zawsze `stream`.
- URL: `/stream/<expires>/<sig>/<sid>/<asset_id>/<dir>/<plik>`.
- Sekret `stream_secret` / `VOD_STREAM_SECRET`: `^[A-Za-z0-9_-]{43,}$`; wymagany przez `serve` przy ustawionym `storage_dir`.
- Termin linku domyślnie 10 min (`stream_ttl`, 5s–1h); odnowienie z wyprzedzeniem po połowie terminu; 410 dla przeterminowanego, 403 dla złego podpisu i pustego sekretu.
- Sesja: najwyżej 12 h; najwyżej 30 nowych sesji na konto na godzinę (429).
- Odpowiedzi tras tokenu: JSON, `Cache-Control: no-store`; bez logowania 401 JSON, nigdy przekierowanie.
- Pliki strumienia: katalogi `0750`, pliki `0640`, niezależnie od umask.
- Shaka Player 4.16.6, `streaming.preferNativeHls: false`, odtwarzanie tylko przez MSE; plugin schematu z `PluginPriority.APPLICATION`, dopasowanie `origin === location.origin` i ścieżka od `/stream/`.
- Zvendorowane pliki w `web/vendor/` z wierszem w `VENDOR.md` (wersja, źródło, sha256); `make check` (`vendor-check`) je sprawdza.
- Teksty UI po polsku i angielsku (`web/admin/locales/{pl,en}.yaml`); commity `typ(zakres): [S5] opis` + `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- `make check` zielony po każdym zadaniu (z `PATH` zawierającym packager, jak w S4).

## Review Focus

1. Karta uśpiona dłużej niż termin: pierwsze żądanie po wybudzeniu dostaje 410; plugin musi odnowić i ponowić niezależnie od zegara, a wiele 410 naraz to jedno odnowienie (Task 8, e2e w Task 9).
2. Redaktor pozbawiony roli w trakcie podglądu: kolejne odnowienie odmawia (403/401), nie przedłuża (Task 6).
3. Zła konfiguracja sekretu: pusty w nginx, inny w aplikacji, z niedozwolonym znakiem — zawsze odmowa i nazwany błąd, nigdy przepuszczenie (Tasks 1, 2, 7).
4. Nagrania z S4 na dysku z trybami `0750`/`0600` i grupą 65532: po wdrożeniu nginx ich nie czyta, dopóki nie przejdzie `media:fix-permissions`; `doctor` musi je wskazać (Tasks 3, 7).
5. Adres spoza własnej domeny z `/stream/` w ścieżce nie może dostać prefiksu sesji (Task 8, e2e w Task 9).

---

### Task 1: Domena sesji, podpisywanie, konfiguracja, ADR-004

**Files:**
- Create: `internal/playback/domain/session.go`, `internal/playback/domain/session_test.go`
- Create: `internal/playback/app/ports.go` (porty i typy aplikacji)
- Create: `internal/playback/adapters/securelink/signer.go`, `signer_test.go`
- Modify: `internal/platform/config/config.go`, `config_test.go`; `deploy/config.example.yaml`
- Create: `docs/adr/004-stream-tokens.md`

**Interfaces:**
- Produces (domain): `type Kind string` z `KindPreview = "preview"`, `KindViewer = "viewer"`; `type Session struct{ ID, AccountID, TitleID, AssetID, StreamDir string; Kind Kind; CreatedAt time.Time }`; `const SessionMaxAge = 12 * time.Hour`, `NewSessionsPerHour = 30`, `DefaultStreamDir = "stream"`; `func NewSessionID() string`; `func ValidSessionID(s string) bool`.
- Produces (app): `type StreamURL struct{ Base string; TTL time.Duration }`; `type MediaURLSigner interface{ Sign(sid, assetID, dir string, now time.Time) (StreamURL, error) }`.
- Produces (securelink): `func New(secret string, ttl time.Duration) (*Signer, error)`; `(*Signer).Sign` jak wyżej; `(*Signer).CheckPath(now time.Time) string` — pełna ścieżka pliku kontrolnego `/stream/<exp>/<sig>/<sid>/_check/stream/check.m3u8` z `sid` = `CheckSessionID` (stała 22 znaki, np. `doctorcheck00000000000`), podpis z `asset` = `_check`, `dir` = `stream`.
- Produces (config): `Config.StreamSecret` (`stream_secret`, `VOD_STREAM_SECRET`), `Config.StreamTTL time.Duration` (`stream_ttl`, `VOD_STREAM_TTL`, domyślnie 10m, 5s–1h), `Config.NginxURL` (`nginx_url`, `VOD_NGINX_URL`, pusty = `base_url`, ta sama walidacja co `base_url`).

- [ ] **Step 1: Testy**
  - `TestNewSessionID`: 22 znaki, `ValidSessionID` true, dwa wywołania różne; `ValidSessionID` false dla 21/23 znaków i znaku spoza base64url.
  - `TestSigner_MatchesNginxExpression`: dla `secret = strings.Repeat("s", 43)`, `now = time.Unix(1_800_000_000, 0)`, `ttl = 10*time.Minute`, sid `AAAAAAAAAAAAAAAAAAAAAA`, asset `11111111-1111-1111-1111-111111111111`, dir `stream`: `exp = 1800000600`; oczekiwany `sig` liczony w teście jako `base64.RawURLEncoding.EncodeToString(md5("1800000600AAAAAAAAAAAAAAAAAAAAAA11111111-1111-1111-1111-111111111111stream " + secret))`; `Base == "/stream/1800000600/<sig>/AAAAAAAAAAAAAAAAAAAAAA/11111111-1111-1111-1111-111111111111/stream/"`, `TTL == 10*time.Minute`, `len(sig) == 22`.
  - `TestSigner_Refuses`: zły sid, asset nie-UUID, dir spoza `stream`/`stream-<n>` → błąd; `New` z sekretem 42 znaki albo z `$` → błąd.
  - `TestSigner_CheckPath`: ścieżka kończy się `/_check/stream/check.m3u8`, podpis jak wyżej dla `_check`/`stream`.
  - Config: `VOD_STREAM_SECRET` z `"`, `$`, spacją albo krótszy niż 43 → błąd z nazwą klucza; poprawny → ustawiony; `VOD_STREAM_TTL=4s` i `2h` → błąd; brak → 10m; `VOD_NGINX_URL=http://nginx` → ustawiony, `ftp://x` → błąd.
- [ ] **Step 2: Uruchom, oczekuj FAIL** — `go test ./internal/playback/... ./internal/platform/config/` → błędy kompilacji / niezdefiniowane.
- [ ] **Step 3: Implementacja** w plikach wyżej; `NewSessionID` z `crypto/rand` (domena: tylko stdlib). ADR-004 (po polsku, krótko): decyzja, odrzucone warianty i konsekwencje z sekcji spec „Podejścia do tokenu”, z regułą o stałych długościach. `config.example.yaml`: komentarz przy `stream_secret` (zalecane przez env), `stream_ttl`, `nginx_url`.
- [ ] **Step 4: Uruchom, oczekuj PASS** — to samo polecenie.
- [ ] **Step 5: Commit** — `feat(playback): [S5] podpisywanie linków do strumienia i konfiguracja sekretu`.

### Task 2: nginx — lokacje `/stream/`, sekret, compose

**Files:**
- Modify: `deploy/nginx/vod.conf`; Create: `deploy/nginx/vod-stream.inc`, `deploy/nginx/templates/vod-stream-secret.inc.template`
- Modify: `deploy/docker/docker-compose.yml`; `cmd/vod/deployfiles_test.go` (dopasuj do zmian)
- Create: `internal/platform/testnginx/testnginx.go` (wydzielony z `cmd/vod/nginx_test.go` `startNginx`: obraz, konfiguracja, `vod-proxy.inc`, `vod-stream.inc`, plik sekretu, dodatkowe pliki, upstream; zwraca bazowy URL i funkcję odczytu logów kontenera)
- Modify: `cmd/vod/nginx_test.go` (użyj `testnginx`); Create: `cmd/vod/nginx_stream_test.go`

**Interfaces:**
- Consumes: `securelink.New`, `(*Signer).Sign`, `CheckPath` (Task 1).
- Produces: `testnginx.Start(t, testnginx.Options{Upstream http.Handler; Secret string; Files map[string][]byte}) (base string, logs func() string)` — `Files` kopiowane do kontenera z trybem `0644` (ścieżki absolutne w kontenerze); `Secret` zapisany jako `/etc/nginx/conf.d/vod-stream-secret.inc` (`set $vod_stream_secret "<secret>";`; pusty sekret też zapisany).

Konfiguracja (ustalona, wykonawca przepisuje 1:1):
- W `vod.conf` na poziomie http (plik jest w `conf.d`): `log_format vod_stream '$remote_addr [$time_local] $status sid=$sid asset=$asset $dir/$rest $body_bytes_sent';`. W `server`: `include /etc/nginx/conf.d/vod-stream-secret.inc;`.
- Dwie lokacje różnią się tylko rozszerzeniem i `Cache-Control` (bez regexowego `map`/`if`, który nadpisałby przechwycenia):
  - `location ~ "^/stream/(?<exp>[0-9]+)/(?<sig>[A-Za-z0-9_-]{22})/(?<sid>[A-Za-z0-9_-]{22})/(?<asset>[0-9a-f-]{36})/(?<dir>stream(?:-[0-9]+)?)/(?<rest>(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+\.(?:m3u8|mpd|vtt))$" { include /etc/nginx/vod-stream.inc; add_header Cache-Control "no-cache" always; }`
  - to samo z `\.(?:mp4|m4s)` i `add_header Cache-Control "private, max-age=600" always;`
  - plik kontrolny: `location ~ "^/stream/(?<exp>[0-9]+)/(?<sig>[A-Za-z0-9_-]{22})/(?<sid>[A-Za-z0-9_-]{22})/(?<asset>_check)/(?<dir>stream)/(?<rest>check\.m3u8)$" { include /etc/nginx/vod-stream.inc; add_header Cache-Control "no-store" always; }`
- `vod-stream.inc`: `if ($vod_stream_secret = "") { return 403; }`, `secure_link $sig,$exp;`, `secure_link_md5 "$secure_link_expires$sid$asset$dir $vod_stream_secret";`, `if ($secure_link = "") { return 403; }`, `if ($secure_link = "0") { return 410; }`, `alias /srv/vod/storage/encoded/$asset/$dir/$rest;`, `disable_symlinks on from=/srv/vod/storage/encoded;`, `types { application/vnd.apple.mpegurl m3u8; application/dash+xml mpd; video/mp4 mp4 m4s; text/vtt vtt; }`, `default_type application/octet-stream;`, `add_header X-Content-Type-Options nosniff always;`, `access_log /var/log/nginx/access.log vod_stream;`.
- Compose: `vod` i `encoder` z `user: "65532:${VOD_NGINX_GID:-101}"`; `vod` env `VOD_STREAM_SECRET: ${VOD_STREAM_SECRET:?set VOD_STREAM_SECRET, see deploy/README.md}` i `VOD_NGINX_URL: http://nginx`; `nginx` env `VOD_STREAM_SECRET` z tym samym `:?`, wolumeny `../nginx/vod-stream.inc:/etc/nginx/vod-stream.inc:ro`, `../nginx/templates:/etc/nginx/templates:ro`, `./storage/encoded:/srv/vod/storage/encoded:ro`. Szablon: `set $vod_stream_secret "${VOD_STREAM_SECRET}";`.

- [ ] **Step 1: Testy** (`cmd/vod/nginx_stream_test.go`, prawdziwy nginx przez `testnginx`): pliki `/srv/vod/storage/encoded/<A>/stream/master.m3u8`, `…/stream/v360/1.m4s`, `…/stream-2/master.m3u8`, `…/stream.old-1/master.m3u8`, `…/<A>/v360.mp4`, `/srv/vod/storage/encoded/_check/stream/check.m3u8`, `/srv/vod/storage/originals/x.mov`. Przypadki (podpis z `securelink`, `now = time.Now()`):
  - poprawny → 200 dla `master.m3u8` (`Content-Type` HLS, `Cache-Control: no-cache`) i `v360/1.m4s` (`private, max-age=600`), 200 dla `stream-2/master.m3u8` podpisanego z `dir = stream-2`;
  - link z `dir = stream` użyty do `stream-2/…` → 403; brak tokenu (`/stream/<A>/stream/master.m3u8`) → 404; zły podpis → 403; podpis dla innego `asset` → 403; podpis dla innego `sid` → 403; termin w przeszłości (`now - 11 min`) → 410;
  - `stream.old-1/master.m3u8`, `../v360.mp4`, `%2e%2e/v360.mp4`, ścieżka do `originals/` → 403 lub 404 (nigdy 200);
  - `CheckPath` → 200;
  - nginx z pustym sekretem i podpisem policzonym z pustym sekretem → 403;
  - po żądaniach log kontenera zawiera `sid=` i `asset=`, a nie zawiera żadnego `sig` użytego w testach.
  - `deployfiles_test.go`: compose ma `VOD_STREAM_SECRET` z `:?` w `vod` i `nginx`, `user` z `VOD_NGINX_GID`, wolumen `encoded` tylko do odczytu.
- [ ] **Step 2: FAIL** — `go test ./cmd/vod/ -run 'Nginx|DeployFiles'`.
- [ ] **Step 3: Implementacja** konfiguracji i `testnginx` jak wyżej.
- [ ] **Step 4: PASS** — to samo; plus istniejące testy nginx bez zmian w zachowaniu.
- [ ] **Step 5: Commit** — `feat(deploy): [S5] nginx wydaje strumień tylko z podpisanym linkiem`.

### Task 3: Tryby plików strumienia i `media:fix-permissions`

**Files:**
- Modify: `internal/media/adapters/files/work.go` (`PublishStream`), `work_test.go`
- Create: `internal/media/adapters/files/perms.go` (`FixPermissions`, `WriteStreamCheck`), `perms_test.go`
- Create: `cmd/vod/mediaperms.go`, `mediaperms_test.go`; Modify: `cmd/vod/main.go` (komenda)

**Interfaces:**
- Produces: `func (s *Storage) WriteStreamCheck() error` — `encoded/_check/stream/check.m3u8` z treścią `#EXTM3U\n#EXT-X-VERSION:3\n`, katalogi `0750`, plik `0640`, nadpisuje.
- Produces: `func FixPermissions(storageDir string, gid int) (fixed int, err error)` — w `encoded/`: każdy katalog `0750`, każdy zwykły plik `0640` (rungi mp4 także), grupa `gid` (`os.Lchown(path, -1, gid)`); dowiązania symboliczne pomijane; zwraca liczbę zmienionych wpisów.
- `PublishStream` przed pierwszym `Rename` przechodzi drzewo `streamDir`: katalogi `0750`, pliki `0640`.
- Komenda `vod media:fix-permissions` (`needsDB: false`): wymaga `storage_dir`; odmawia jako root (`os.Geteuid() == 0` → błąd „run as the owner of storage_dir”); woła `FixPermissions(dir, os.Getgid())`; wypisuje `fixed <n> entries`.

- [ ] **Step 1: Testy**
  - `TestPublishStream_SetsModes`: `syscall.Umask(0o077)` (przywrócony w `t.Cleanup`), strumień w `work/` z plikami `0600` i katalogiem `0700` → po publikacji wszystkie katalogi pod `encoded/<id>/stream` `0750`, pliki `0640`.
  - `TestWriteStreamCheck`: plik i tryby jak wyżej; drugi zapis nie zwraca błędu; `EncodedDirs` (istniejący) nie zwraca `_check`.
  - `TestFixPermissions_S4Layout`: `encoded/<id>/` `0700`, `stream/` `0700`, plik `0600`, `v360.mp4` `0600`, dowiązanie symboliczne → po wywołaniu tryby `0750`/`0640`, grupa = `os.Getgid()`, dowiązanie nietknięte, `fixed > 0`; drugie wywołanie → `fixed == 0`.
  - `TestMediaFixPermissions`: bez `storage_dir` → błąd; z euid 0 (hak testowy jak `doctor.SetEUIDForTest`) → błąd.
- [ ] **Step 2: FAIL** — `go test ./internal/media/adapters/files/ ./cmd/vod/ -run 'Publish|StreamCheck|FixPermissions'`.
- [ ] **Step 3: Implementacja.**
- [ ] **Step 4: PASS**; `go test ./internal/media/...` zielone (integracja z prawdziwym packagerem też).
- [ ] **Step 5: Commit** — `feat(media): [S5] pliki strumienia czytelne dla grupy nginx i komenda naprawy uprawnień`.

### Task 4: Tabela sesji i adapter Postgres

**Files:**
- Create: `migrations/00009_playback_sessions.sql`
- Create: `internal/playback/adapters/postgres/queries/playback.sql`, `postgres.go`, `postgres_test.go`; Modify: `sqlc.yaml` (nowy pakiet `gen` dla playback, wzorem media)

**Interfaces:**
- Produces (app, w `ports.go`): `type Sessions interface { Create(ctx context.Context, s domain.Session) error; Get(ctx context.Context, id string) (*domain.Session, error); CountSince(ctx context.Context, accountID string, since time.Time) (int, error) }` (`Get` zwraca `nil, nil` dla nieznanego); `type Recordings interface { Playing(ctx context.Context, titleID string) (assetID string, err error); State(ctx context.Context, assetID string) (state string, titleID string, err error) }` (`""` gdy brak).
- Produces (postgres): `NewSessions(pool) *Sessions`, `NewRecordings(pool) *Recordings` (zapytania wprost do `assets`, jak `media/adapters/postgres.Titles` do `titles`).
- Migracja: `playback_sessions (id text PRIMARY KEY CHECK (length(id) = 22), kind text NOT NULL CHECK (kind IN ('preview','viewer')), account_id uuid NOT NULL REFERENCES users (id), title_id uuid NOT NULL REFERENCES titles (id), asset_id uuid NOT NULL REFERENCES assets (id), stream_dir text NOT NULL, created_at timestamptz NOT NULL)`, `CREATE INDEX playback_sessions_account_created ON playback_sessions (account_id, created_at)`; Down usuwa tabelę. (Nazwę tabeli kont sprawdź w `00003_identity.sql`.)

- [ ] **Step 1: Testy** (`testdb.New`): Create + Get zwraca to samo (czas z dokładnością do µs); Get nieznanego → `nil, nil`; CountSince liczy tylko sesje konta od `since`; `Playing` zwraca gotowe nagranie tytułu, `""` bez gotowego; `State` zwraca stan i tytuł, `""` dla nieznanego i nie-UUID.
- [ ] **Step 2: FAIL** — `go test ./internal/playback/adapters/postgres/`.
- [ ] **Step 3: Migracja, zapytania, `make sqlc`, adapter.**
- [ ] **Step 4: PASS.**
- [ ] **Step 5: Commit** — `feat(playback): [S5] sesje odtwarzania w bazie`.

### Task 5: Usługa — start podglądu i odnowienie

**Files:**
- Create: `internal/playback/app/service.go`, `service_test.go` (fałszywe `Sessions`, `Recordings`, `MediaURLSigner`, zegar)

**Interfaces:**
- Consumes: Task 1 (domena, `MediaURLSigner`), Task 4 (`Sessions`, `Recordings`).
- Produces: `func NewService(s Sessions, r Recordings, signer MediaURLSigner, now func() time.Time) *Service`; `type Grant struct{ SID, AssetID string; Stream StreamURL }`; `func (s *Service) StartPreview(ctx context.Context, accountID, titleID string) (Grant, error)`; `func (s *Service) Renew(ctx context.Context, accountID string, kind domain.Kind, sid string) (Grant, error)`; błędy `ErrNoRecording`, `ErrForbidden`, `ErrGone`, `ErrLimit`.

Reguły (ze spec): Start — `CountSince(account, now-1h) >= 30` → `ErrLimit`; `Playing(title) == ""` → `ErrNoRecording`; nowa sesja (`NewSessionID`, `KindPreview`, `DefaultStreamDir`); podpis. Renew — nieznany `sid`, inne konto albo inny `kind` → `ErrForbidden` (bez rozróżniania, żeby nie zdradzać istnienia sesji); `now - CreatedAt > SessionMaxAge` → `ErrGone`; `State(asset) != "ready"` → `ErrGone` (w PR 1 zastąpione nie ma plików); podpis tego samego `sid`/`asset`/`dir`.

- [ ] **Step 1: Testy**: start bez nagrania → `ErrNoRecording`; start z 30 sesjami w ostatniej godzinie → `ErrLimit`, z 30 sprzed 61 min → OK; start zapisuje sesję `preview` z `stream` i zwraca podpis z jej `sid`; renew: cudze konto, sesja `viewer` z `KindPreview`, nieznany sid → `ErrForbidden`; sesja sprzed 12 h 1 s → `ErrGone`; nagranie zastąpione → `ErrGone`; poprawne → ten sam `sid`/`asset`, nowy podpis z `now`.
- [ ] **Step 2: FAIL** — `go test ./internal/playback/app/`.
- [ ] **Step 3: Implementacja.**
- [ ] **Step 4: PASS.**
- [ ] **Step 5: Commit** — `feat(playback): [S5] wydawanie i odnawianie linków podglądu`.

### Task 6: Trasy panelu i strażnik JSON

**Files:**
- Modify: `internal/identity/adapters/web/web.go` (`RequireAdminJSON`), test obok
- Create: `internal/playback/adapters/web/web.go`, `web_test.go`
- Modify: `cmd/vod/main.go` (montaż), Create: `cmd/vod/playback.go` (składanie: sekret, signer, usługa; odmowa startu `serve` z `storage_dir` bez sekretu)

**Interfaces:**
- Consumes: Task 5 `Service`.
- Produces: `func (w *Web) RequireAdminJSON(next http.Handler) http.Handler` — jak `RequireAdmin` (ta sama autoryzacja przy każdym żądaniu, więc odebrana rola działa od razu), ale brak/zła sesja → 401 `{"error":"auth"}` z `Content-Type: application/json`, bez przekierowania.
- Produces: `playbackweb.New(Deps{Service, SameOrigin, Log})`, `Routes(r chi.Router)` (ścieżki względem `/admin`): `POST /titles/{id}/recording/stream` → `StartPreview(principal.ID, id)`; `POST /stream-sessions/{sid}/renew` → `Renew(principal.ID, KindPreview, sid)`. Obie za `RequireAdminJSON` i `SameOrigin`, poza grupą z przekierowującym `RequireAdmin`.
- Odpowiedź 200: `{"sid","asset","base","ttl_s","hls":"master.m3u8","dash":"manifest.mpd"}` (`ttl_s` = całkowite sekundy). Błędy: `ErrNoRecording` → 404 `{"error":"no_recording"}`, `ErrForbidden` → 403 `forbidden`, `ErrGone` → 404 `gone`, `ErrLimit` → 429 `limit`, inne → 500 `{"error":"server"}` z logiem. Każda odpowiedź `Cache-Control: no-store`.

- [ ] **Step 1: Testy** (httptest z prawdziwym routerem panelu i sesją admina jak w istniejących testach panelu): bez ciasteczka → 401 JSON (nie 303); konto, któremu odebrano rolę admina po zalogowaniu → 401; `Sec-Fetch-Site: cross-site` → 403 (strażnik SameOrigin); start → 200 z polami i `no-store`; każdy błąd usługi → właściwy status i `error`; `cmd/vod`: `serve` (składanie) z `storage_dir` bez sekretu → błąd z nazwą `stream_secret`.
- [ ] **Step 2: FAIL** — `go test ./internal/identity/... ./internal/playback/... ./cmd/vod/`.
- [ ] **Step 3: Implementacja.**
- [ ] **Step 4: PASS.**
- [ ] **Step 5: Commit** — `feat(playback): [S5] trasy podglądu w panelu`.

### Task 7: Plik kontrolny i `vod doctor`

**Files:**
- Modify: `cmd/vod/main.go` (`serve` po starcie mediów woła `WriteStreamCheck`; `runDoctor` dokłada sprawdzenia), Create: `cmd/vod/streamcheck.go`, `streamcheck_test.go`

**Interfaces:**
- Consumes: `(*Signer).CheckPath` (Task 1), `WriteStreamCheck` (Task 3), `Recordings`-podobne zapytanie o gotowe nagrania (lista id; dodaj w adapterze playback `ReadyAssets(ctx) ([]string, error)` z testem).
- Produces: `func streamChecks(ctx context.Context, cfg config.Config, ready func(context.Context) ([]string, error), client *http.Client) []doctor.Check` — tylko przy ustawionym `storage_dir`:
  - `stream_secret`: brak → FAIL „set VOD_STREAM_SECRET (see deploy/README.md)”;
  - `stream_files`: dla każdego gotowego nagrania katalog `encoded/<id>/stream` i `master.m3u8` czytelne dla grupy (`mode&0o050 == 0o050` / `0o040`) i z grupą procesu → OK; inaczej FAIL z liczbą i do 3 id + „run vod media:fix-permissions”;
  - `stream_nginx`: GET `(nginx_url || base_url) + CheckPath(now)` z limitem 5 s: 200 → OK; 403 → FAIL „nginx and the app hold different stream secrets”; 404 → FAIL „nginx cannot see the recording files (mount, permissions)”; błąd połączenia/DNS/TLS → FAIL „cannot reach nginx at <url>: <err>”; inny status → FAIL ze statusem.

- [ ] **Step 1: Testy**: httptest serwer zwracający 200/403/404 i zamknięty adres → cztery różne komunikaty; plik `0600` w gotowym nagraniu → `stream_files` FAIL z id; poprawne tryby → OK; bez sekretu → `stream_secret` FAIL; `serve` zapisuje plik kontrolny (test składania).
- [ ] **Step 2: FAIL** — `go test ./cmd/vod/ -run Stream`.
- [ ] **Step 3: Implementacja.**
- [ ] **Step 4: PASS.**
- [ ] **Step 5: Commit** — `feat(ops): [S5] doctor sprawdza sekret, uprawnienia i nginx`.

### Task 8: Odtwarzacz podglądu w panelu

**Files:**
- Create: `web/vendor/shaka-player.ui.js`, `web/vendor/shaka-controls.css` (z `https://cdn.jsdelivr.net/npm/shaka-player@4.16.6/dist/shaka-player.ui.js` i `…/dist/controls.css`), wiersze w `web/vendor/VENDOR.md` (+ licencja Apache-2.0 w opisie)
- Create: `web/admin/static/preview.js`
- Modify: `web/admin/pages/title_edit.html` (przycisk „Podgląd” przy gotowym nagraniu, kontener odtwarzacza, komunikat), `web/admin/locales/{pl,en}.yaml`, `web/admin/static/admin.css` (wymiary odtwarzacza)

**Interfaces:**
- Consumes: trasy z Task 6 (`POST …/recording/stream`, `POST /admin/stream-sessions/{sid}/renew`).
- Produces: `window.vodStream = { rewrite(uri, base, origin) }` (czysta funkcja do testu e2e) i hak zegara `window.vodStreamClock` (`{mono(): number, wall(): number}`; domyślnie `performance.now()` i `Date.now()`), czytany przy każdym użyciu.

Algorytm (nie wynika z sygnatur; reszta to decyzje wykonawcy):

```js
// cur = {sid, base, ttlMs, gotMono, gotWall}; renewing = null (wspólne odnowienie)
rewrite(uri, base, origin): u = new URL(uri); if (u.origin !== origin || !u.pathname.startsWith('/stream/')) return uri;
  p = u.pathname.split('/');            // ['', 'stream', exp, sig, sid, asset, dir, ...plik]
  if (p.length < 8) return uri; u.pathname = base + p.slice(7).join('/'); return u.toString();
stale(): half = cur.ttlMs / 2; return clock.mono() - cur.gotMono > half || clock.wall() - cur.gotWall > half;
renew(): renewing ??= post(`/admin/stream-sessions/${cur.sid}/renew`).then(set).finally(() => renewing = null); return renewing;
plugin(uri, req, type, progress, headers, cfg): stream = isOwnStream(uri)
  op = async () => { if (stream && stale()) await renew();
    sent = cur.base;
    try { return await fetchOp(rewrite(uri, cur.base, location.origin)) }
    catch (e) { if (!stream || status(e) !== 410) throw e;
      if (cur.base === sent) await renew();        // inne 410 z tej chwili czekają na to samo odnowienie
      return await fetchOp(rewrite(uri, cur.base, location.origin)) } }
  return new shaka.util.AbortableOperation(op(), abort)   // abort przerywa bieżące fetchOp
```

- `fetchOp` = `shaka.net.HttpFetchPlugin.parse(…)` (jego `.promise`); rejestracja `shaka.net.NetworkingEngine.registerScheme('http'|'https', plugin, shaka.net.NetworkingEngine.PluginPriority.APPLICATION)`.
- Nieudane odnowienie → `shaka.util.Error` (CRITICAL, NETWORK) z `data[0] = {vodRenewal: klasa}`, klasa z odpowiedzi: 401 `auth`, 403 `forbidden`, 404 `gone`, 429 `limit`, sieć/5xx `network`. UI: komunikat z `titles.preview_error.<klasa>`; krytyczny `BAD_HTTP_STATUS` 403 z `/stream/` → `titles.preview_error.refresh`.
- Start: brak `MediaSource` i `ManagedMediaSource` → `titles.preview_unsupported`; `player.configure({streaming: {preferNativeHls: false}})`; ładuje `base + dash`; po `load()` `getLoadMode() !== shaka.Player.LoadMode.MEDIA_SOURCE` → `unload()` i `preview_unsupported`. Błąd pierwszego żądania manifestu (np. lokalnie bez nginx) → `titles.preview_unavailable`.
- Teksty pl: „Podgląd”, „Zamknij podgląd”, `preview_unsupported` „Ta przeglądarka nie odtworzy podglądu. Zaktualizuj ją albo użyj innej.”, `preview_unavailable` „Strumień nie odpowiada. Na serwerze bez nginx podgląd nie działa (zob. README).”, `preview_error.auth` „Sesja panelu wygasła. Zaloguj się ponownie.”, `forbidden` „Brak dostępu do podglądu.”, `gone` „Nagranie nie jest już dostępne. Odśwież stronę.”, `limit` „Zbyt wiele otwarć podglądu. Spróbuj za chwilę.”, `network` „Problem z połączeniem. Spróbuj ponownie.”, `refresh` „Odśwież stronę, aby kontynuować.”; odpowiedniki en.

- [ ] **Step 1: Test szablonu** (adminweb): gotowe nagranie → przycisk z `data-title` i skrypty `shaka-player.ui.js`, `preview.js`; niegotowe → brak przycisku i skryptów; `make vendor-check` z nowymi wierszami.
- [ ] **Step 2: FAIL** — `go test ./internal/catalog/adapters/adminweb/ -run Preview`.
- [ ] **Step 3: Implementacja** (pobierz pliki, policz sha256, `preview.js`, szablon, teksty).
- [ ] **Step 4: PASS** + `make vendor-check`.
- [ ] **Step 5: Commit** — `feat(admin): [S5] podgląd nagrania w panelu`.

### Task 9: e2e przez prawdziwy nginx i dokumentacja wdrożenia

**Files:**
- Create: `e2e/preview_test.go`; Modify: `e2e/e2e_test.go` (opcja `startWith` z nginx przed `serve`, jeśli potrzebna)
- Modify: `deploy/README.md`, `README.md` (sekcja deweloperska)

**Interfaces:**
- Consumes: `testnginx.Start` (Task 2), całość.

- [ ] **Step 1: Test e2e** (`//go:build e2e`):
  - przygotowanie: krótki klip testowy (30 s, 640x360, z dźwiękiem) zakodowany i spakowany w teście tak, jak robi to `TestEncoderIntegration_*` (te same narzędzia z `PATH`; brak narzędzi → `t.Skip` z tym samym komunikatem co tam); nagranie w bazie jako `ready`; `serve` z `VOD_STREAM_SECRET` z testu, `VOD_STREAM_TTL=6s`; nginx przez `testnginx` z plikami strumienia w `/srv/vod/storage/encoded/<id>/stream/` i upstreamem do `serve`; przeglądarka otwiera panel przez nginx;
  - `TestPreviewPlays`: logowanie, strona tytułu, „Podgląd” → zdarzenie `playing` na `<video>` w ciągu 15 s; axe bez naruszeń;
  - `TestPreviewRecoversFrom410`: przed kliknięciem `window.vodStreamClock = {mono: () => 0, wall: () => 0}` (odnowienie z wyprzedzeniem nigdy nie zachodzi); odtwarzanie, po 8 s przewinięcie na 20 s; w logu nginx pojawia się linia `410` z `sid` sesji, a po niej `200` z tym samym `sid`; `video.currentTime > 20` i brak komunikatu błędu;
  - `TestPreviewRewriteKeepsForeignURLs`: `window.vodStream.rewrite('https://cdn.example/stream/1/a/b/c/stream/x.m4s', '/stream/9/s/i/a/stream/', location.origin)` zwraca adres bez zmian, a ten sam z własnym originem dostaje prefiks;
  - `TestPreviewUnsupportedWithoutMSE`: `page.AddScriptToEvaluateOnNewDocument` usuwa `MediaSource` i `ManagedMediaSource` → po kliknięciu widoczny `preview_unsupported`.
- [ ] **Step 2: FAIL** — `make e2e` (lub `go test -tags e2e ./e2e/ -run Preview`).
- [ ] **Step 3: Poprawki, aż przejdzie;** `deploy/README.md`: generowanie sekretu (`openssl rand -base64 32 | tr '+/' '-_' | tr -d '='`), `.env` z `VOD_STREAM_SECRET`, systemd (plik `/etc/nginx/conf.d/vod-stream-secret.inc`, bez niego nginx nie wstaje; `www-data` w grupie `vod`; `storage_dir` = `/srv/vod/storage`, bo tam patrzy `alias`), krok `media:fix-permissions` po aktualizacji (Docker `docker compose run --rm encoder media:fix-permissions`, systemd `sudo -u vod vod media:fix-permissions`), `vod doctor` po wdrożeniu, rozwiązywanie problemów (każdy strumień 403 = różne sekrety; 404 = montowanie/uprawnienia), zmiana sekretu przerywa trwające seanse, logi nginx rotowane po 14 dniach. `README.md`: lokalnie `vod serve` bez nginx nie odtworzy podglądu.
- [ ] **Step 4: PASS** — `make check` zielony.
- [ ] **Step 5: Commit** — `test(e2e): [S5] podgląd przez nginx` i `docs(deploy): [S5] sekret strumienia, uprawnienia, doctor`.
