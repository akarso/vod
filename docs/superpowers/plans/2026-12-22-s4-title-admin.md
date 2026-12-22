# S4, PR 1: edycja tytułów w panelu: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Cel:** admin i redaktor prowadzą katalog w panelu: lista tytułów, tworzenie i edycja (slug, rok, czas, nazwa i opis per język), zdjęcia, publikacja i wycofanie (stan „wkrótce” = opublikowany bez wideo).

**Architektura:** reguły w `catalog/domain`, przypadki użycia w nowym `catalog/app.Editor`, zapis w `catalog/adapters/postgres` (zapytania admina + zdarzenia przez `eventbus` w tej samej transakcji), pliki przez port `app.ImageStore` z adapterem `catalog/adapters/files`, HTTP w nowym `catalog/adapters/adminweb` podpiętym do grupy `/admin` modułu identity.

**Stack:** Go, pgx + sqlc + goose, chi, `html/template` + Alpine (panel), chromedp + axe (E2E).

**Spec:** `docs/superpowers/specs/2026-12-22-s4-title-admin-design.md`

## Global Constraints

- Warstwy: `catalog/domain` tylko stdlib; `catalog/app` nie importuje adapterów; `platform/*` nie importuje `catalog`.
- Kontrakt motywu bez zmian; publiczne zapytania katalogu bez zmian (widz widzi tylko `published`).
- Walidacja: nazwa w `default_locale` wymagana, 1–200 znaków; opis ≤ 5000 znaków; rok 0 lub 1900…(bieżący rok + 2); czas 0 lub 1…600; slug `ValidSlug`, unikalny.
- Slug zmienialny tylko gdy `first_published_at IS NULL`.
- Zdjęcia: JPEG/PNG/WebP z zawartości (`http.DetectContentType`), ≤ 10 MB, nazwa `titles/<slug>/<uuid>.<jpg|png|webp>`; plik usuwany z dysku tylko pod `titles/`.
- Współbieżność: `version` w formularzu; każda zmiana tytułu (treść, publikacja, zdjęcia) robi `version = version + 1` z warunkiem `version = $n`; brak trafienia → `domain.ErrVersionConflict`.
- Zdarzenia `TitlePublished` / `TitleUnpublished`, payload `{"title_id","slug","by_user_id"}`, tylko przy zmianie stanu, w tej samej transakcji.
- Import YAML nie zmienia `published` istniejących tytułów; podbija `version`; nowy opublikowany tytuł dostaje `first_published_at = now()`.
- POST panelu: `SameOrigin` + `RequireAdmin`; po sukcesie 303 (PRG) z `?ok=<klucz>`.
- Teksty panelu po polsku i angielsku w `web/admin/locales/{pl,en}.yaml`.

## Review Focus

- **Podwójne kliknięcie „Opublikuj” albo dwie karty:** druga próba dostaje komunikat o zmianie w międzyczasie, w `domain_events` jest dokładnie jedno `TitlePublished`. Test: zadanie 3 (`TestRepo_PublishTwiceSameVersionOneEvent`).
- **Wycofanie i ponowna publikacja:** `first_published_at` się nie zmienia, slug zostaje zablokowany. Test: zadanie 3 (`TestRepo_RepublishKeepsFirstPublishedAt`) i zadanie 2 (`TestEditor_SlugLockedAfterUnpublish`).
- **Plik większy niż 10 MB albo nie-obraz z rozszerzeniem .jpg:** komunikat przy formularzu zdjęć, nie 500, nic nie zapisane. Test: zadanie 5 (`TestUpload_TooLarge`, `TestUpload_HTMLDisguisedAsJPEG`).
- **Usunięcie zdjęcia, którego pliku już nie ma na dysku:** powiązanie usunięte, strona bez błędu. Test: zadanie 2 (`TestEditor_DeleteImageMissingFileStillUnlinks`).
- **Opis EN bez nazwy EN:** błąd przy polu nazwy EN („podaj nazwę albo usuń opis”), nie cicha utrata opisu. Test: zadanie 1 (`TestValidate_SynopsisWithoutName`).

---

### Task 1: Reguły tytułu (domain)

**Files:**
- Create: `internal/catalog/domain/edit.go`
- Test: `internal/catalog/domain/edit_test.go`

**Interfaces:**
- Produces (w `catalog/domain`):
  - `type TitleInput struct { Slug string; Year, DurationMin int; Texts map[string]Translation }`
  - `type FieldErrors map[string]string` — pole → klucz komunikatu i18n; pola: `slug`, `year`, `duration_min`, `name.<locale>`, `synopsis.<locale>`.
  - `func (in TitleInput) Validate(defaultLocale string, locales []string, thisYear int) FieldErrors` (nil = poprawne; języki spoza `locales` → błąd `name.<loc>`).
  - `func SuggestSlug(name string) string` — małe litery, polskie znaki → ASCII (ą→a, ć→c, ę→e, ł→l, ń→n, ó→o, ś→s, ź→z, ż→z), reszta nie-alfanumeryczna → `-`, zlepione/skrajne `-` usunięte, max 80 znaków bez urwanego `-`.
  - `type AdminTitle struct { ID string; Slug string; Year, DurationMin int; Published bool; FirstPublishedAt *time.Time; Version int; UpdatedAt time.Time; Texts map[string]Translation; Images []string }`, `func (t AdminTitle) SlugLocked() bool` (= `FirstPublishedAt != nil`).
  - Błędy: `ErrVersionConflict`, `ErrSlugTaken`, `ErrSlugLocked`, `ErrImageType`.
  - `func ImageExtFor(head []byte) (ext string, err error)` — `http.DetectContentType` jest w `net/http`, więc domena dostaje listę sygnatur sama: JPEG `FF D8 FF`, PNG `89 50 4E 47 0D 0A 1A 0A`, WebP `RIFF????WEBP`; inaczej `ErrImageType`.
  - Klucze komunikatów: `err.required`, `err.too_long`, `err.year_range`, `err.duration_range`, `err.slug_format`, `err.slug_taken`, `err.slug_locked`, `err.name_for_synopsis`, `err.unknown_locale`.

- [ ] **Step 1: Testy** (`edit_test.go`):
  - `TestValidate_OK`: `{Slug:"wesele", Year:2019, DurationMin:120, Texts:{"pl":{"Wesele","…"}}}` → `nil`.
  - `TestValidate_DefaultNameRequired`: brak `pl` → `{"name.pl":"err.required"}`.
  - `TestValidate_Bounds`: rok 1899 i `thisYear+3` → `year`; 1900, `thisYear+2`, 0 → OK; czas 601 → `duration_min`, 600 i 0 → OK; nazwa 201 znaków (runy, z polskimi znakami) → `name.pl`=`err.too_long`; opis 5001 → `synopsis.pl`.
  - `TestValidate_SynopsisWithoutName`: `"en":{Name:"", Synopsis:"x"}` → `{"name.en":"err.name_for_synopsis"}`.
  - `TestValidate_UnknownLocale`: `"de"` przy `locales=[pl,en]` → `name.de`=`err.unknown_locale`.
  - `TestValidate_SlugFormat`: `"Wesele"`, `"a--b"`, `""` → `slug`=`err.slug_format`.
  - `TestSuggestSlug`: `"Noc w hotelu „Pod Złotą Gwiazdą”"` → `"noc-w-hotelu-pod-zlota-gwiazda"`; `"  Łódź!! "` → `"lodz"`; `""` → `""`; 120 znaków → ≤ 80, bez `-` na końcu.
  - `TestImageExtFor`: nagłówki JPEG/PNG/WebP → `jpg`/`png`/`webp`; `<html>` i GIF → `ErrImageType`.
  - `TestAdminTitle_SlugLocked`.
- [ ] **Step 2:** `go test ./internal/catalog/domain/` → FAIL (undefined).
- [ ] **Step 3:** Implementacja w `edit.go`.
- [ ] **Step 4:** `go test ./internal/catalog/domain/` → PASS.
- [ ] **Step 5: Commit** `feat(catalog): reguły edycji tytułu i podpowiedź sluga`

### Task 2: Przypadki użycia (app.Editor)

**Files:**
- Create: `internal/catalog/app/editor.go`
- Test: `internal/catalog/app/editor_test.go`

**Interfaces:**
- Consumes: zadanie 1.
- Produces (w `catalog/app`):
  - `type AdminRepository interface { ListAll(ctx) ([]domain.AdminTitle, error); Get(ctx, id string) (domain.AdminTitle, error); Create(ctx, in domain.TitleInput) (id string, err error); Update(ctx, id string, version int, in domain.TitleInput) error; SetPublished(ctx, id string, version int, published bool, byUserID string) error; AddImage(ctx, id string, version int, path string) error; MoveImageFirst(ctx, id string, version int, path string) error; RemoveImage(ctx, id string, version int, path string) error }` — `Get` nieistniejącego → `domain.ErrNotFound`; konflikt wersji → `domain.ErrVersionConflict`; zajęty slug → `domain.ErrSlugTaken`.
  - `type ImageStore interface { Put(ctx, name string, r io.Reader) error; Delete(ctx, name string) error }` — `Delete` nieistniejącego pliku zwraca `nil`.
  - `type Editor struct`; `func NewEditor(repo AdminRepository, images ImageStore /* nil = brak media_dir */, defaultLocale string, locales []string, now func() time.Time) *Editor`.
  - Metody: `List(ctx) ([]domain.AdminTitle, error)`, `Get(ctx, id)`, `Create(ctx, in) (id string, fe domain.FieldErrors, err error)`, `Update(ctx, id string, version int, in) (domain.FieldErrors, error)`, `Publish(ctx, id string, version int, byUserID string) error`, `Unpublish(ctx, id string, version int, byUserID string) error`, `AddImage(ctx, id string, version int, r io.Reader) error`, `MakeImageFirst(ctx, id string, version int, path string) error`, `DeleteImage(ctx, id string, version int, path string) error`, `ImagesEnabled() bool`.
  - `const MaxImageBytes = 10 << 20`; `var ErrImageTooLarge`.

- [ ] **Step 1: Testy** (fake repo w pamięci z wersjami + fake ImageStore liczący Put/Delete):
  - `TestEditor_CreateValidates`: brak nazwy PL → `fe["name.pl"]`, repo nie wołane.
  - `TestEditor_CreateSlugTakenIsFieldError`: repo zwraca `ErrSlugTaken` → `fe["slug"]=="err.slug_taken"`, `err==nil`.
  - `TestEditor_UpdateVersionConflict`: → `errors.Is(err, domain.ErrVersionConflict)`.
  - `TestEditor_SlugLockedAfterUnpublish`: tytuł z `FirstPublishedAt` i `Published=false`, update ze zmienionym slugiem → `fe["slug"]=="err.slug_locked"`; ten sam slug → OK.
  - `TestEditor_PublishPassesUser`: fake repo dostaje `published=true`, `byUserID`.
  - `TestEditor_AddImageNamesAndChecksType`: JPEG → `Put` z nazwą `titles/<slug>/<uuid>.jpg` (regexp), repo `AddImage` z tą ścieżką; HTML → `domain.ErrImageType`, brak `Put`; 10 MB + 1 → `ErrImageTooLarge`, brak `Put` i brak wywołania repo.
  - `TestEditor_AddImageRepoFailRemovesFile`: repo `AddImage` zwraca `ErrVersionConflict` → `Delete` wgranego pliku.
  - `TestEditor_DeleteImageOnlyRemovesPanelFiles`: ścieżka `titles/x/a.jpg` → `Delete` wołane; `wesele.jpg` (z importu) → nie.
  - `TestEditor_DeleteImageMissingFileStillUnlinks`: `Delete` zwraca błąd → `DeleteImage` zwraca `nil` (błąd tylko w logu), repo `RemoveImage` wołane przed `Delete`.
  - `TestEditor_ImagesDisabled`: `images=nil` → `AddImage` zwraca błąd `ErrImagesDisabled`, `ImagesEnabled()==false`.
- [ ] **Step 2:** `go test ./internal/catalog/app/ -run Editor` → FAIL.
- [ ] **Step 3:** `editor.go`: czyta pierwsze 512 B do `ImageExtFor`, potem całość przez `io.LimitReader(MaxImageBytes+1)`; UUID z `github.com/google/uuid` (jest w `go.mod`).
- [ ] **Step 4:** `go test ./internal/catalog/...` → PASS.
- [ ] **Step 5: Commit** `feat(catalog): przypadki użycia edycji tytułów i zdjęć`

### Task 3: Postgres: migracja, zapytania admina, zdarzenia, import

**Files:**
- Create: `migrations/00004_title_admin.sql`, `internal/catalog/adapters/postgres/queries/admin.sql`, `internal/catalog/adapters/postgres/admin.go`
- Modify: `internal/catalog/adapters/postgres/queries/catalog.sql` (`UpsertTitle`), `internal/catalog/adapters/postgres/postgres.go` (`Import`), wygenerowane `gen/`
- Test: `internal/catalog/adapters/postgres/admin_test.go`, `internal/catalog/adapters/postgres/postgres_test.go`

**Interfaces:**
- Consumes: `app.AdminRepository` (zadanie 2), `eventbus.Event`.
- Produces: `type Publisher interface { Publish(ctx context.Context, tx pgx.Tx, e eventbus.Event) error }`; `func NewAdminRepo(pool *pgxpool.Pool, pub Publisher, now func() time.Time) *AdminRepo` implementujące `app.AdminRepository`. Typy zdarzeń: stałe `EventTitlePublished = "TitlePublished"`, `EventTitleUnpublished = "TitleUnpublished"`.

- [ ] **Step 1: Migracja** `00004`: `ALTER TABLE titles ADD COLUMN version int NOT NULL DEFAULT 1, ADD COLUMN first_published_at timestamptz; UPDATE titles SET first_published_at = now() WHERE published;` + Down. `UpsertTitle`: przy konflikcie bez `published`, z `version = titles.version + 1`; przy wstawieniu `first_published_at = CASE WHEN $6 THEN now() END`. `make sqlc`.
- [ ] **Step 2: Testy** (testdb, fake `Publisher` zapisujący do `domain_events` przez prawdziwy `eventbus.Bus` albo wstawiający w tej samej tx; preferuj prawdziwy `eventbus.New(pool, time.Now)`):
  - `TestRepo_CreateAndGet`: tworzy z PL+EN → `Get` zwraca teksty, `Version==1`, `Published==false`.
  - `TestRepo_SlugTaken`: drugi `Create` z tym samym slugiem → `ErrSlugTaken` (unique violation `23505`).
  - `TestRepo_UpdateWithStaleVersion`: → `ErrVersionConflict`, dane bez zmian.
  - `TestRepo_PublishWritesEventInSameTx`: publikacja → jeden wiersz `domain_events` typu `TitlePublished` z payloadem; `first_published_at` ustawione.
  - `TestRepo_PublishTwiceSameVersionOneEvent`: dwa `SetPublished(…, v, true)` → drugi `ErrVersionConflict`, jedno zdarzenie.
  - `TestRepo_PublisherFailRollsBack`: `Publisher` zwraca błąd → `published` bez zmian, brak zdarzenia.
  - `TestRepo_RepublishKeepsFirstPublishedAt`: publish → unpublish → publish: `first_published_at` z pierwszej publikacji; zdarzenia: Published, Unpublished, Published.
  - `TestRepo_ImagesOrder`: Add a, b, c → `[a b c]`; `MoveImageFirst(c)` → `[c a b]`; `RemoveImage(a)` → `[c b]`; każda operacja podbija `version`.
  - `TestRepo_ListAllIncludesDrafts`: szkic i opublikowany, ostatnio zmieniony pierwszy.
  - `TestImport_KeepsPublishedOfExistingTitle` (`postgres_test.go`): import z `published: true` → opublikowany; tytuł wycofany przez `AdminRepo`; ponowny import z `published: true` → dalej nieopublikowany, `version` wyższa.
- [ ] **Step 3:** `go test ./internal/catalog/adapters/postgres/` → FAIL.
- [ ] **Step 4:** `admin.go` + zapytania w `admin.sql` (lista z nazwą w `default_locale` przez osobne zapytanie tłumaczeń, jak `hydrate`). Wszystkie operacje w `db.WithTx`; `SetPublished` publikuje zdarzenie tylko, gdy stan się zmienia (`UPDATE … WHERE id=$1 AND version=$2 RETURNING published_before` albo odczyt w tx). Istniejące testy importu dopasuj do nowej reguły `published`, jeśli któryś zakładał nadpisanie.
- [ ] **Step 5:** `go test ./internal/...` → PASS.
- [ ] **Step 6: Commit** `feat(catalog): zapis tytułów z wersją, zdarzenia publikacji, import bez nadpisywania publikacji`

### Task 4: Pliki zdjęć i panel: nawigacja, self-check, montowanie tras

**Files:**
- Create: `internal/catalog/adapters/files/images.go`, `internal/catalog/adapters/files/images_test.go`
- Modify: `internal/platform/admin/admin.go`, `internal/identity/adapters/web/web.go`, `internal/platform/doctor/doctor.go`, `cmd/vod/main.go`
- Test: `internal/platform/admin/admin_test.go` (nowy lub istniejący), `internal/identity/adapters/web/web_test.go`, `internal/platform/doctor/doctor_test.go`

**Interfaces:**
- Produces:
  - `func files.NewImageStore(mediaDir string) (*files.ImageStore, error)` (implementuje `app.ImageStore`; `os.OpenRoot`; `Put`: tworzy katalogi, zapis do `*.tmp` + `Rename`; `Put`/`Delete` odrzucają nazwy spoza `titles/` i z `..`).
  - `admin.Renderer`: `func (r *Renderer) AddNav(labelKey, url string)`, `func (r *Renderer) Nav(currentPath string) []NavItem` (Active = najdłuższy pasujący prefiks; `/admin/` tylko dokładnie), `func (r *Renderer) Check(fixtures map[string]any) error` (strona z mapy renderowana z podanym VM, reszta jak dziś).
  - `identityweb.Deps.AdminRoutes func(r chi.Router)` — wołane wewnątrz `r.Route("/admin", …)` po trasach logowania; `func (w *Web) SameOrigin(next http.Handler) http.Handler` (eksport istniejącego `sameOrigin`).
  - `cmd/vod`: `func registerSubscriptions(bus *eventbus.Bus)` (pusta, wołana w `serve` i `worker`); `serve` tworzy `eventbus.New(pool, time.Now)` bez `Run`.
  - `doctor`: check `media_titles_writable` (gdy `media_dir` ustawiony): `MkdirAll(<media>/titles)`, `CreateTemp` + usunięcie; błąd → `OK=false`, Detail z błędem.

- [ ] **Step 1: Testy:**
  - `TestImageStore_PutDelete`: `Put("titles/a/x.jpg")` → plik jest, brak `*.tmp`; `Delete` → brak; `Delete` nieistniejącego → `nil`.
  - `TestImageStore_RejectsOutsideTitles`: `Put("x.jpg")`, `Put("titles/../x.jpg")`, `Delete("wesele.jpg")` → błąd, nic nie zapisane/usunięte.
  - `TestNav_ActiveByPrefix`: `AddNav("nav.titles","/admin/titles")`; `Nav("/admin/titles/123")` → Tytuły aktywne, Pulpit nie; `Nav("/admin/")` → Pulpit aktywny.
  - `TestCheck_UsesFixtures`: strona wymagająca pola `.Titles` przechodzi `Check` z fixture, a bez niego zwraca błąd.
  - `TestAdminRoutes_MountedUnderAdmin` (identity web): `AdminRoutes` rejestruje `GET /titles` → `GET /admin/titles` z sesją admina = 200, bez sesji = 303 na `/admin/login`.
  - `TestDoctor_MediaTitlesWritable`: katalog tylko do odczytu (`chmod 0o555`, pomiń gdy root) → check niezielony; zapisywalny → zielony.
  - Dashboard: istniejący test pulpitu dalej zielony, nawigacja z `Nav`.
- [ ] **Step 2:** testy → FAIL.
- [ ] **Step 3:** Implementacja; `adminDashboard` używa `w.Admin.Nav(r.URL.Path)`; `AddNav("nav.dashboard","/admin/")` przy tworzeniu renderera w `serve`; klucze `nav.titles` w locale panelu. Sprawdź, że `Bus.Publish` działa bez `Run` (test w `eventbus_test.go`: `TestPublish_WithoutRun`), inaczej `serve` nie może publikować.
- [ ] **Step 4:** `go test ./internal/... ./cmd/...` → PASS.
- [ ] **Step 5: Commit** `feat(admin): nawigacja panelu, trasy modułów pod /admin, zapis zdjęć, bus w serve`

### Task 5: Strony panelu (adminweb)

**Files:**
- Create: `internal/catalog/adapters/adminweb/adminweb.go`, `internal/catalog/adapters/adminweb/adminweb_test.go`, `web/admin/pages/titles.html`, `web/admin/pages/title_edit.html`
- Modify: `web/admin/locales/{pl,en}.yaml`, `web/admin/static/admin.css`, `cmd/vod/main.go` (wiring + `Check` z fixtures)

**Interfaces:**
- Consumes: `app.Editor` (zadanie 2), `admin.Renderer.Nav/Check` i `identityweb.Deps.AdminRoutes` (zadanie 4), `theme.Engine.Path` (link „Zobacz na stronie”).
- Produces: `type Deps struct { Editor *app.Editor; Admin *admin.Renderer; SameOrigin func(http.Handler) http.Handler; Engine func() (*theme.Engine, error); SiteName string; Log *slog.Logger }`; `func Routes(d Deps) func(r chi.Router)`; `func CheckFixtures() map[string]any` (dla `titles`, `title_edit`).
- Trasy (względem `/admin`, wszystkie za `RequireAdmin` z grupy): `GET /titles`, `GET /titles/new`, `POST /titles`, `GET /titles/{id}`, `POST /titles/{id}`, `POST /titles/{id}/publish`, `POST /titles/{id}/unpublish`, `POST /titles/{id}/images`, `POST /titles/{id}/images/first`, `POST /titles/{id}/images/delete` (pole `path`). POST-y przez `SameOrigin`. Upload: `http.MaxBytesReader(MaxImageBytes + 1 MiB)`, `ParseMultipartForm(1 MiB)`.
- Kody `?ok=`: `saved`, `created`, `published`, `unpublished`, `image_added`, `image_first`, `image_deleted`. Błędy: walidacja → 422 z formularzem i wpisanymi wartościami; konflikt wersji → 409 z komunikatem `err.version_conflict` („Ktoś zmienił ten tytuł w międzyczasie. Odśwież i wprowadź zmiany ponownie.”) i wpisanymi wartościami obok aktualnych; nieznane `id` → 404; obraz zły/za duży → 422 na stronie edycji z komunikatem przy zdjęciach.

- [ ] **Step 1: Testy** (`adminweb_test.go`: router chi z `Routes`, fake `RequireAdmin` wstawiający `admin.Principal`, prawdziwy `Editor` na testdb lub fake repo — preferuj testdb + `NewAdminRepo`, tymczasowy media_dir):
  - `TestTitles_ListShowsDraftsAndPublished`: oba wiersze, etykiety „Szkic”/„Opublikowany”.
  - `TestTitles_CreatePRG`: POST poprawny → 303 na `/admin/titles/<id>?ok=created`; GET tej strony zawiera nazwę.
  - `TestTitles_CreateInvalidKeepsInput`: brak nazwy PL, rok 1800 → 422, w HTML wpisany rok `1800`, komunikaty przy polach, `aria-describedby` wskazuje id komunikatu, podsumowanie błędów.
  - `TestTitles_StaleVersionIs409`: dwa POST-y z tą samą wersją → drugi 409 z komunikatem i wpisanymi wartościami.
  - `TestTitles_SlugReadonlyAfterPublish`: po publikacji formularz ma `readonly` na slugu; POST z innym slugiem → 422 `err.slug_locked`.
  - `TestTitles_PublishThenVisiblePublicly`: publish → `?ok=published`; publiczny `GET /catalog/<slug>` (adapter web katalogu na tej samej bazie) → 200.
  - `TestUpload_OK`: multipart z małym JPEG → 303 `?ok=image_added`, plik pod `titles/<slug>/`, `<img src="/media/titles/…">` na stronie.
  - `TestUpload_TooLarge`: 11 MB → 422, komunikat, brak pliku.
  - `TestUpload_HTMLDisguisedAsJPEG`: `<html>` jako `x.jpg` z `Content-Type: image/jpeg` → 422, brak pliku.
  - `TestTitles_PostWithoutSameOrigin403`: POST z `Origin: https://evil.example` → 403 (prawdziwy `SameOrigin` z identity).
  - `TestTitles_UnknownID404`.
  - `TestCheckFixtures_RenderAllPages`: `renderer.Check(adminweb.CheckFixtures())` → nil.
- [ ] **Step 2:** `go test ./internal/catalog/adapters/adminweb/` → FAIL.
- [ ] **Step 3: Strony:**
  - `titles.html`: H1 „Tytuły”, przycisk „Nowy tytuł”, tabela (nazwa → link do edycji, slug, rok, stan, „zmieniono” w formacie `2006-01-02 15:04`); pusto: „Brak tytułów. Dodaj pierwszy.”
  - `title_edit.html`: podsumowanie błędów (`role="alert"`, linki do pól); pola: slug (z podpowiedzią z `SuggestSlug` w nowym, jeśli pusty; `readonly` + objaśnienie gdy zablokowany), rok, czas (min), dla każdego języka motywu `<fieldset><legend>` z nazwą i opisem (`textarea`); ukryte `version`; „Zapisz”. Stan + „Opublikuj” / „Wycofaj do szkicu” (osobne formularze; Alpine `@submit` z `confirm()`), link „Zobacz na stronie” gdy opublikowany. Sekcja zdjęć: miniatury (pierwsza oznaczona „pierwsze”), przy każdej „Ustaw jako pierwsze” i „Usuń” (formularze POST z `path` i `version`), formularz wgrania (`accept="image/jpeg,image/png,image/webp"`), wskazówka o poziomym zdjęciu ~1920×1080, JPEG do ~400 KB; bez `media_dir`: komunikat „Zdjęcia wymagają skonfigurowanego katalogu mediów (VOD_MEDIA_DIR)”.
  - Komunikat `?ok=` jako `role="status"`.
- [ ] **Step 4:** Wiring w `serve`: `files.NewImageStore` (gdy `media_dir`), `postgres.NewAdminRepo(pool, bus, time.Now)`, `app.NewEditor(…, engine.DefaultLocale(), engine.Locales(), time.Now)`, `AddNav("nav.titles","/admin/titles")`, `identityweb.Deps.AdminRoutes: adminweb.Routes(…)`, `adminR.Check(adminweb.CheckFixtures())`.
- [ ] **Step 5:** `go test ./... && go build -o bin/vod ./cmd/vod` → PASS.
- [ ] **Step 6: Commit** `feat(catalog): panel tytułów — lista, formularz, publikacja, zdjęcia`

### Task 6: Wdrożenie, E2E, dokumentacja

**Files:**
- Modify: `deploy/docker/docker-compose.yml`, `deploy/systemd/vod.service`, `deploy/nginx/vod.conf`, `deploy/README.md`, `e2e/identity_test.go` (pomocnik logowania), `cmd/vod/deploylimits_test.go` (jeśli testuje pliki deploy), `/home/karolk/Documents/projects/duperele/teatr_polonia/docs/VOD/ROADMAP.md` (poza repo)
- Create: `e2e/admin_titles_test.go`

**Interfaces:**
- Consumes: wszystkie trasy z zadania 5; `startWith`, `browser`, `axe`, `waitLink` z E2E.
- Produces: `func signInAdmin(t *testing.T, a app, ctx context.Context, email string)` w E2E (wydzielone z `TestAdminSignsInWithEmailedLink`).

- [ ] **Step 1: Deploy:**
  - compose: usługa `vod` dostaje własną listę `volumes:` = lista z `x-app` + `- ./media/titles:/srv/vod/media/titles` (rw); `worker`, `migrate`, `nginx` bez zmian (ro).
  - systemd `vod.service`: `ReadWritePaths=/srv/vod/media/titles` (`media_dir` z `deploy/config.example.yaml` to `/srv/vod/media`). `vod-worker.service` bez zmian.
  - nginx: `location ~ ^/admin/titles/[^/]+/images$ { client_max_body_size 11m; include /etc/nginx/vod-proxy.inc; proxy_pass …; }` (jak istniejąca lokacja aplikacji).
  - Test (istniejący `deploylimits_test.go` lub nowy `deployfiles_test.go` w `cmd/vod`): `TestDeploy_OnlyServeWritesMediaTitles` — compose: w `vod` jest mount `./media/titles` bez `:ro`, w `worker` nie; `TestDeploy_NginxUploadLimit` — `vod.conf` zawiera `client_max_body_size 11m` w lokacji `/admin/titles/…/images`, globalnie dalej `1m`. Najpierw FAIL, potem zmiany.
- [ ] **Step 2: E2E** `TestAdminManagesTitle` (`e2e/admin_titles_test.go`): `admin:create`, `signInAdmin`, menu „Tytuły” → lista (axe), „Nowy tytuł” → wpisz nazwę PL `Ogród o zmierzchu`, slug podpowiedziany `ogrod-o-zmierzchu`, rok 2023 → Zapisz → `[role=status]` (axe na formularzu); wgraj PNG 1600×900 (`writePNG`, `chromedp.SetUploadFiles`) → miniatura widoczna; „Opublikuj” (confirm zaakceptowany: `page.HandleJavaScriptDialog` albo bez JS-confirm w teście przez `chromedp.ListenTarget`) → status; publiczny `/catalog/ogrod-o-zmierzchu` → H1 `Ogród o zmierzchu`, obraz z `/media/titles/` załadowany.
- [ ] **Step 3:** `go test -count=1 -tags e2e ./e2e/ -run 'AdminManagesTitle|AdminSignsIn'` → PASS.
- [ ] **Step 4: Dokumentacja:** `deploy/README.md`: zdjęcia z panelu w `media/titles/` (jedyny katalog z zapisem dla `vod`; właściciel = użytkownik aplikacji; `vod doctor` sprawdza zapis); import YAML = jednorazowe załadowanie, nie zmienia publikacji istniejących tytułów. ROADMAP §S4: „Publikacja niezależna od wideo (stan „wkrótce”); odtwarzanie tylko gdy `AssetReady` (S5)” i podział S4 na 4 PR-y (tytuły, upload, encoding, packaging).
- [ ] **Step 5:** `make check` → kod 0.
- [ ] **Step 6: Commit** `feat(deploy): zapis zdjęć tylko dla serve, limit uploadu w nginx; e2e panelu tytułów`
