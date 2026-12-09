# S1 Walking Skeleton — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Pusta, ale prawdziwa aplikacja VOD: binarka z trybami, baza, outbox na River, health, silnik motywów ze stroną główną PL/EN, CI i artefakty deployu.

**Architecture:** Modularny monolit, hexagonal pragmatycznie (ADR-002). Jedna binarka `cmd/vod`. Storefront przez `html/template` z nakładką FS: motyw z dysku nad `default` (embed) (ADR-001). Zdarzenia przez transakcyjny outbox na River (ADR-003). Zero npm, zależności zvendorowane (ADR-005).

**Tech Stack:** Go 1.26, chi, pgx v5, goose, sqlc, River, YAML lib, Alpine.js (vendored), testcontainers-go, GitHub Actions, nginx, systemd, docker-compose, PostgreSQL 18.

**Spec:** `/home/karolk/Documents/projects/duperele/teatr_polonia/docs/VOD/ROADMAP.md` (ADR-001..005, S1, §2 testy) oraz `TASK_DESCRIPTION.md`.

## Global Constraints

- Moduł Go: `github.com/akarso/vod`.
- Build: `go build -mod=vendor ./cmd/vod`; brak npm, `package.json`, bundlera.
- `internal/*/domain` importuje wyłącznie stdlib; moduł nie importuje `adapters` innego modułu.
- Tryby binarki: `serve`, `worker`, `migrate`, `version`, `doctor`, `theme:check`, `theme:fixtures`, `theme:preview`.
- Config: plik + env (env wygrywa); motyw instalacji w `VOD_THEME_DIR`.
- Motyw dostaje wyłącznie view-modele; kontrakt `contract: 1`; niekompatybilny major → aplikacja nie startuje.
- Funkcje szablonów w S1: `t`, `asset`, `url`.
- Brak pliku w motywie instalacji → fallback do `default`.
- Biblioteki JS w `web/vendor/` z `VENDOR.md` (wersja, źródło, SHA256); CI sprawdza sumy.
- Nowa zależność tylko z wpisem w `docs/adr/`.
- Każdy handler zdarzenia idempotentny (`processed_events(event_id, handler)`).
- Język UI: PL domyślnie, EN dodatkowo.

## Review Focus

- Motyw z brakującym wymaganym plikiem / złym YAML → `theme:check` kończy się kodem ≠0 z nazwą pliku (test w Task 5).
- Klucz `t` bez tłumaczenia w danym języku → fallback na język bazowy, nie pusty string ani panic (Task 5).
- Ścieżka `asset`/szablonu z `..` w motywie nie wychodzi poza katalog motywu (Task 5).
- Ten sam event dostarczony dwa razy → handler wykonuje efekt raz (Task 3).
- `/readyz` przy niedostępnej bazie → 503, `/healthz` nadal 200 (Task 4).
- Zła/brakująca konfiguracja (np. brak `DATABASE_URL`) → czytelny błąd, nie panic (Task 1).

---

### Task 1: Szkielet, config, tryby binarki, test architektury

**Files:**
- Create: `go.mod`, `cmd/vod/main.go`, `internal/platform/config/config.go`, `internal/platform/config/config_test.go`, `internal/platform/logx/logx.go`, `internal/platform/arch/arch_test.go`, `internal/platform/version/version.go`, `.gitignore`, `Makefile`
- Create (puste pakiety z `doc.go`): `internal/{catalog,media,encoding,playback,entitlement,commerce,payment,accesscode,identity,reporting,notification,settings}/{domain,app,adapters}/doc.go`

**Interfaces:**
- Produces: `config.Config{HTTPAddr, DatabaseURL, ThemeDir, DefaultLocale string; Locales []string; LogLevel string}`; `config.Load(path string, getenv func(string) string) (Config, error)`; `version.String() string`; `logx.New(level string) *slog.Logger`. `main` dispatchuje podkomendy przez `map[string]func(ctx, cfg, args) error`.

- [ ] **Step 1: Failing tests** w `config_test.go`: `TestLoad_EnvOverridesFile` (plik YAML `http_addr: :8080`, env `VOD_HTTP_ADDR=:9000` → `:9000`), `TestLoad_MissingDatabaseURL` (błąd zawiera `DATABASE_URL`), `TestLoad_Defaults` (DefaultLocale `pl`, Locales `[pl en]`, HTTPAddr `:8080`).
- [ ] **Step 2:** `go test ./internal/platform/config/...` → FAIL (brak pakietu).
- [ ] **Step 3:** `go mod init github.com/akarso/vod`; zaimplementuj `Load` (YAML + `VOD_*` env, walidacja). Wybór biblioteki YAML (`goccy/go-yaml` vs `gopkg.in/yaml.v3`) zapisz w `docs/adr/006-yaml.md` (co daje, ile kodu oszczędza).
- [ ] **Step 4:** `go test ./internal/platform/config/...` → PASS.
- [ ] **Step 5: Test architektury** `arch_test.go` (`golang.org/x/tools/go/packages`): `TestDomainImportsOnlyStdlib` (każdy pakiet `internal/*/domain` ma tylko importy stdlib), `TestNoCrossModuleAdapterImports` (pakiet z `internal/A/...` nie importuje `internal/B/adapters/...`, A≠B). Z pustymi pakietami `doc.go` przechodzi; sprawdź, że celowy zły import w tymczasowym pakiecie go łamie.
- [ ] **Step 6:** `main.go`: `version` drukuje `version.String()`; nieznana podkomenda → usage, exit 2; pozostałe tryby zwracają `errNotImplemented` do czasu własnych tasków. Test: `go run ./cmd/vod version` wypisuje wersję.
- [ ] **Step 7:** `go vet ./... && go test ./...` → PASS. Commit `feat(platform): szkielet, config i test architektury`.

### Task 2: Baza, migracje, sqlc, testcontainers

**Files:**
- Create: `internal/platform/db/db.go`, `internal/platform/db/tx.go`, `internal/platform/db/db_test.go`, `internal/platform/db/testdb/testdb.go`, `migrations/00001_domain_events.sql`, `sqlc.yaml`, `internal/platform/db/queries/events.sql`, `internal/platform/db/gen/*` (wygenerowane, w repo)
- Modify: `cmd/vod/main.go` (tryb `migrate`)

**Interfaces:**
- Consumes: `config.Config.DatabaseURL`.
- Produces: `db.Open(ctx, url string) (*pgxpool.Pool, error)`; `db.WithTx(ctx, pool *pgxpool.Pool, fn func(pgx.Tx) error) error` (rollback przy błędzie/panic); `db.Migrate(ctx, url string) error` (goose, migracje z `embed.FS`); `testdb.New(t *testing.T) *pgxpool.Pool` (świeży Postgres 18 w testcontainers, zmigrowany; `t.Skip`, gdy brak Dockera tylko przy `-short`).
- Tabele: `domain_events(id uuid pk, type text, payload jsonb, occurred_at timestamptz)`, `processed_events(event_id uuid, handler text, processed_at timestamptz, primary key(event_id, handler))`.

- [ ] **Step 1: Failing tests** w `db_test.go`: `TestMigrate_CreatesTables` (po `Migrate` istnieją obie tabele), `TestWithTx_RollsBackOnError` (insert w fn zwracającej błąd → 0 wierszy), `TestWithTx_CommitsOnSuccess`.
- [ ] **Step 2:** `go test ./internal/platform/db/...` → FAIL.
- [ ] **Step 3:** Zaimplementuj `Open`, `WithTx`, `Migrate`, `testdb.New`, migrację `00001`. Zależności: pgx, goose, testcontainers-go (ostatnie tylko testy).
- [ ] **Step 4:** `sqlc.yaml` + `events.sql` (`InsertDomainEvent`, `MarkProcessed :execrows`); wygeneruj przez `go run github.com/sqlc-dev/sqlc/cmd/sqlc generate` (narzędzie przypięte w `tools.go`, build tag `tools`). Wynik commitowany.
- [ ] **Step 5:** Podepnij `migrate` w `main`. Ręcznie: `docker run` Postgres + `go run ./cmd/vod migrate` → ok.
- [ ] **Step 6:** `go test ./internal/platform/db/...` → PASS. `go mod vendor`. Commit `feat(platform): baza, migracje, sqlc`.

### Task 3: Eventbus + outbox na River

**Files:**
- Create: `internal/platform/eventbus/eventbus.go`, `internal/platform/eventbus/worker.go`, `internal/platform/eventbus/eventbus_test.go`, `migrations/00002_river.sql` (lub `river migrate-up` przez API River w `db.Migrate`)
- Modify: `cmd/vod/main.go` (tryb `worker`)

**Interfaces:**
- Consumes: `db.WithTx`, `testdb.New`.
- Produces:
  - `type Event struct{ ID uuid.UUID; Type string; Payload json.RawMessage; OccurredAt time.Time }`
  - `type Handler func(ctx context.Context, tx pgx.Tx, e Event) error`
  - `type Bus struct{...}`; `eventbus.New(pool *pgxpool.Pool, clock func() time.Time) *Bus`
  - `(*Bus) Subscribe(name, eventType string, h Handler)` (przed startem)
  - `(*Bus) Publish(ctx context.Context, tx pgx.Tx, e Event) error` — zapis do `domain_events` + `river.InsertManyTx` (jeden job na subskrybenta), w transakcji `tx`
  - `(*Bus) Workers() *river.Workers`; `(*Bus) Run(ctx) error` uruchamia klienta River.
  - Wrapper handlera: w jednej tx `INSERT processed_events ... ON CONFLICT DO NOTHING`; 0 wierszy → pomiń, inaczej wywołaj `Handler`.

- [ ] **Step 1: Failing tests** (testcontainers): `TestPublish_RollbackDropsEventAndJobs` (Publish w tx, rollback → brak w `domain_events` i `river_job`), `TestPublish_CommitDeliversToSubscriber` (handler wywołany raz), `TestHandler_DuplicateDeliveryRunsOnce` (ten sam event dwa razy do tego samego handlera → efekt raz), `TestTwoSubscribers_EachGetsEvent`.
- [ ] **Step 2:** uruchom → FAIL.
- [ ] **Step 3:** Zaimplementuj `Bus` jak w interfejsie; generyczny worker River z args `{EventID, Handler}`, który ładuje event z `domain_events`.
- [ ] **Step 4:** Podepnij `worker` w `main` (`Bus.Run` do SIGTERM, graceful). Wpis ADR dla River w `docs/adr/`.
- [ ] **Step 5:** `go test ./internal/platform/eventbus/...` → PASS. Commit `feat(platform): eventbus z transakcyjnym outboxem`.

### Task 4: Serwer HTTP, health/readiness, doctor

**Files:**
- Create: `internal/platform/httpx/server.go`, `internal/platform/httpx/health.go`, `internal/platform/httpx/health_test.go`, `internal/platform/doctor/doctor.go`, `internal/platform/doctor/doctor_test.go`
- Modify: `cmd/vod/main.go` (`serve`, `doctor`)

**Interfaces:**
- Produces: `httpx.NewRouter(deps Deps) chi.Router` gdzie `Deps{Log *slog.Logger; Pinger interface{ Ping(context.Context) error }; Mount func(chi.Router)}`; `/healthz` → 200 `ok`; `/readyz` → 200 gdy `Ping` ok, inaczej 503. `doctor.Run(ctx, cfg, pool) []Check` z `Check{Name string; OK bool; Detail string}`; `doctor` w `main` wychodzi kodem 1, gdy jakikolwiek `!OK`.
- Server: `http.Server` z timeoutami (ReadHeader, Idle), graceful shutdown po SIGTERM, request-id + slog access log.

- [ ] **Step 1: Failing tests:** `TestHealthz_AlwaysOK`, `TestReadyz_503WhenPingFails` (fake Pinger), `TestReadyz_200WhenPingOK`, `TestDoctor_ReportsDBDown`.
- [ ] **Step 2:** → FAIL. **Step 3:** implementacja. **Step 4:** → PASS.
- [ ] **Step 5:** Ręcznie: `serve` + `curl :8080/readyz` → 200; po zatrzymaniu Postgresa → 503.
- [ ] **Step 6:** Commit `feat(platform): serwer HTTP, health i doctor`.

### Task 5: Silnik motywów, motyw default, narzędzia theme:*

**Files:**
- Create: `internal/platform/theme/{engine.go,overlay.go,manifest.go,funcs.go,viewmodel.go,fixtures.go,check.go,preview.go}` + `*_test.go`, `internal/platform/i18n/i18n.go` + test
- Create: `web/themes/default/{theme.yaml,layouts/base.html,pages/home.html,partials/header.html,partials/footer.html,locales/pl.yaml,locales/en.yaml,static/css/theme.css}`, `web/themes/default/embed.go`, `web/vendor/alpine.min.js`, `web/vendor/VENDOR.md`
- Create: `internal/platform/theme/testdata/golden/{home.pl.html,home.en.html}`, `docs/theme-contract.md`
- Modify: `cmd/vod/main.go` (`theme:check`, `theme:fixtures`, `theme:preview`; `serve` montuje stronę główną)

**Interfaces:**
- Produces:
  - `theme.ContractVersion = 1`
  - `theme.Manifest{Name string; Version string; Contract int; Extends string; Locales []string}`; `theme.LoadManifest(fsys fs.FS) (Manifest, error)`
  - `theme.Overlay(top, base fs.FS) fs.FS` — odczyt z `top`, brak pliku → `base`; ścieżki z `..` odrzucane
  - `theme.NewEngine(themeFS fs.FS, bundle *i18n.Bundle, assetVersion string) (*Engine, error)` — błąd, gdy `Contract` major ≠ 1 lub brakuje wymaganych plików (`layouts/base.html`, `pages/home.html`)
  - `(*Engine) Render(w io.Writer, page string, locale string, vm any) error`
  - `type HomeVM struct{ SiteName string; Locale string; AltLocales []LocaleLink; Title string }` (view-model, stabilny)
  - `i18n.Bundle`; `i18n.Load(fsys fs.FS, base string) (*Bundle, error)`; `(*Bundle) T(locale, key string) string` — fallback: żądany język → domyślny → sam klucz
  - `theme.Check(engine *Engine) []error`: renderuje każdą stronę na fixture'ach dla każdego języka z manifestu
  - Funkcje szablonu: `t`, `asset` (dopisuje `?v=<hash>`), `url`
  - Embed: `themes/default` w `web/themes/default/embed.go` (`var FS embed.FS`); `VOD_THEME_DIR` nakłada się przez `Overlay(os.DirFS(dir), default)`.

- [ ] **Step 1: Failing tests:**
  - `TestOverlay_FallsBackToBase`, `TestOverlay_PrefersTop`, `TestOverlay_RejectsTraversal` (`../x` → błąd).
  - `TestLoadManifest_RejectsBadYAML`, `TestNewEngine_RejectsContract2` (komunikat zawiera `contract`), `TestNewEngine_MissingRequiredFile`.
  - `TestT_FallbackChain` (en brak klucza → pl; brak w obu → klucz).
  - `TestRenderHome_Golden` PL i EN (porównanie z `testdata/golden`, aktualizacja flagą `-update`); `TestRenderHome_EscapesHTML` (`SiteName` z `<script>` jest escape'owane).
  - `TestRender_ThemeDirOverridesDefault` (tmp dir z własnym `pages/home.html` zmienia wynik bez rebuildu).
  - `TestCheck_FailsOnBrokenTemplate` (motyw z `{{ .Nope }}` → błąd z nazwą pliku).
- [ ] **Step 2:** `go test ./internal/platform/theme/... ./internal/platform/i18n/...` → FAIL.
- [ ] **Step 3:** Zaimplementuj wg interfejsów (`html/template`, `template.FuncMap`, szablony parsowane z `fs.FS` przez `ParseFS`). Motyw `default`: layout z `<html lang>`, `<link rel=alternate hreflang>`, przełącznik PL/EN, skip-link, Alpine ładowany z `/static/vendor/alpine.min.js`. Alpine: pobierz wersję przypiętą, wpisz URL, wersję i SHA256 do `VENDOR.md`.
- [ ] **Step 4:** → PASS. Wygeneruj golden (`-update`), obejrzyj ręcznie.
- [ ] **Step 5:** `theme:fixtures` (JSON view-modeli na stdout), `theme:check` (kod ≠0 przy błędach), `theme:preview` (serwer na fixture'ach, bez bazy, `--addr`). `serve` serwuje `/`, `/en/` (hreflang) i `/static/*` z nakładki.
- [ ] **Step 6:** Ręcznie: `theme:preview`, zmiana `theme.css` w `VOD_THEME_DIR` → zmiana widoczna po odświeżeniu bez rebuildu.
- [ ] **Step 7:** Commit `feat(theme): silnik motywów, motyw default, theme:*`.

### Task 6: CI i skrypt sum vendor

**Files:**
- Create: `.github/workflows/ci.yml`, `scripts/verify-vendor.sh`, `.golangci.yml`
- Modify: `Makefile` (`lint`, `test`, `build`, `check`)

**Interfaces:**
- Consumes: `web/vendor/VENDOR.md` — tabela `plik | wersja | źródło | sha256`.
- Produces: `scripts/verify-vendor.sh` kończy kodem ≠0 przy niezgodnej sumie lub pliku bez wpisu.

- [ ] **Step 1: Test skryptu** (shell lub Go test w `scripts/`): po zmianie bajtu w `web/vendor/alpine.min.js` skrypt zwraca błąd z nazwą pliku; na czystym repo zwraca 0.
- [ ] **Step 2:** zaimplementuj `verify-vendor.sh`; sprawdź oba przypadki.
- [ ] **Step 3:** `ci.yml`: kroki `golangci-lint`, `go vet`, `go test ./...` (z usługą Docker dla testcontainers), `go build -mod=vendor ./cmd/vod`, `go mod vendor` + `git diff --exit-code vendor go.mod go.sum`, `vod theme:check`, `scripts/verify-vendor.sh`.
- [ ] **Step 4:** Lokalnie `make check` → zielony. (Działanie workflow na GitHubie weryfikowane po pushu.)
- [ ] **Step 5:** Commit `ci: github actions, lint i sumy vendor`.

### Task 7: Artefakty deployu (nginx, systemd, docker-compose)

**Files:**
- Create: `deploy/nginx/vod.conf`, `deploy/systemd/vod.service`, `deploy/systemd/vod-worker.service`, `deploy/docker/Dockerfile`, `deploy/docker/docker-compose.yml`, `deploy/README.md`, `deploy/config.example.yaml`

**Interfaces:**
- Consumes: `serve` na `:8080`, `VOD_THEME_DIR`, `/static/*` z katalogu motywu.
- Produces: compose z usługami `postgres`, `vod` (serve), `worker`, `nginx`; nginx proxy do `vod`, `/static/` serwowane z motywu, miejsce na TLS (certyfikaty montowane, bez zakodowanych domen).

- [ ] **Step 1:** `nginx -t -c` na `vod.conf` (przez `docker run nginx` lub lokalny nginx) → ok.
- [ ] **Step 2:** `docker compose -f deploy/docker/docker-compose.yml up --build -d`; `curl localhost/readyz` → 200, `curl localhost/` → strona główna PL; `curl localhost/en/` → EN.
- [ ] **Step 3:** Podmień plik w zamontowanym `themes/` → zmiana widoczna bez rebuildu obrazu (kryterium Done S1).
- [ ] **Step 4:** `systemd-analyze verify` na unitach (jeśli dostępne); `deploy/README.md`: kroki instalacji.
- [ ] **Step 5:** Commit `feat(deploy): nginx, systemd, docker-compose`.

### Task 8: Staging i auto-deploy (zablokowany do dostarczenia serwera)

- [ ] **Step 1:** Poproś o: host/domenę testową, dostęp SSH lub rejestr obrazów, sposób zarządzania sekretami GitHub.
- [ ] **Step 2:** Dodaj job `deploy-staging` w `ci.yml` (po zielonym `main`).
- [ ] **Step 3:** Weryfikacja: staging pod domeną testową pokazuje stronę główną PL/EN; podmiana pliku w `VOD_THEME_DIR` zmienia wygląd.

---

## Self-review

- **Pokrycie S1:** tryby binarki (T1,2,3,4,5), config/slog (T1), pgx+sqlc+goose (T2), River+outbox (T3), health (T4), test architektury (T1), theme engine/default/check/preview (T5), CI + sumy (T6), nginx/systemd/compose (T7), staging (T8, zależny od klienta).
- **Spójność typów:** `config.Config.ThemeDir`/`DefaultLocale` używane w T4/T5; `testdb.New` z T2 używane w T3; `Overlay`, `Engine`, `i18n.Bundle` zdefiniowane w T5.
- **Poza S1:** auth, katalog, upload, admin, `asset`-resize (`img`), `money`, `date`, `flag` (dojdą z kolejnymi slice'ami).
- **Założenia do potwierdzenia:** wersje bibliotek (najnowsze stabilne w momencie T1/T2/T5), biblioteka YAML (ADR-006).
