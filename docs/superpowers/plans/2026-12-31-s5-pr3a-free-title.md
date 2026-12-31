# S5 PR 3a — darmowy tytuł: prawo do oglądania, sesje widza, logowanie z powrotem

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Redakcja oznacza tytuł jako darmowy, a zalogowany widz może otworzyć i odnawiać sesję odtwarzania tego tytułu; niezalogowany wraca po logowaniu na stronę odtwarzacza.

**Architecture:** Nowy moduł `entitlement` (tabela `entitlements`, reguła `free_offer`), przełącznik w module `catalog` (wzór: publikacja), nowe przypadki użycia w `playback` (wspólna bramka `WatchGate`, sesja widza, atomowy limit) za portami okablowanymi w `cmd/vod`, kontekst widza w `internal/platform/viewer`, `next` w linkach logowania (`identity`). Strony odtwarzacza jeszcze nie ma (3c); trasa `watch` istnieje już w routingu motywu, bo `next` ją waliduje.

**Tech Stack:** Go 1.26, chi, pgx/v5, sqlc v1.30.0 (`make sqlc`), goose, testcontainers (`testdb.New`), chromedp e2e.

**Spec:** `docs/superpowers/specs/2026-12-28-s5-playback-design.md`: „PR 3 — darmowy tytuł dla widza” (Podejścia, Wspólna bramka, 3a), „Wydawanie i odnawianie”, „Odtwarzacz i odnawianie w przeglądarce” (klasy błędów).

## Global Constraints

- Limit: 30 nowych sesji na konto na godzinę, wspólny dla podglądu i widza; liczenie i wstawienie pod `pg_advisory_xact_lock(3, hashtext(<konto>))` (identity używa klas 1 i 2).
- Klasy błędów JSON: `auth` (401), `forbidden` (403), `not_found` (404), `no_recording` (404), `gone` (404), `limit` (429), `server` (500). Odpowiedzi sesji z `Cache-Control: no-store`.
- `/watch/*` przy wyłączonych kontach widzów albo bez `storage_dir`: zawsze 404 JSON `{"error":"not_found"}`, dla każdej metody.
- `next`: tylko adres strony odtwarzacza z routingu motywu (`/catalog/<slug>/watch` dla języka domyślnego, `/<język>/catalog/<slug>/watch` dla pozostałych), `url.Parse`, pusty schemat i host, żaden bajt < 0x20 ani 0x7F, bez `\`, do 512 znaków; sprawdzany przy POST i przed przekierowaniem, adres przekierowania budowany od nowa.
- `entitlements`: `ON DELETE RESTRICT` dla `account_id` i `title_id`; unikalny częściowy indeks `(account_id, title_id) WHERE source = 'free_offer'`.
- Przełącznik z pliku seed tylko przy wstawianiu tytułu (jak `published`).
- Kolejność wdrożenia od 3a (motyw Polonii czyta `LoginVM.Next`, którego stara binarka nie zna, a `serve` renderuje strony przy starcie): wdrożenie — najpierw binarka, potem motyw; wycofanie — najpierw motyw, potem binarka. Nowa binarka ze starym motywem działa, tylko formularz logowania pomija `next` (widz ląduje na koncie).
- Przełącznik „darmowy” zostaje wyłączony na produkcji do 3c: bez strony odtwarzacza sesję da się otworzyć przez API i oglądać w zewnętrznym odtwarzaczu bez watermarku (README).
- Commity: `typ(zakres): [S5] opis` po polsku, stopka `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- `make check` przed każdym commitem kończącym zadanie (PATH: `export PATH=$HOME/.local/bin:$HOME/go/bin:$PATH`). Znane flaki: `TestNginx_RealConfig` „subtitles: 502”, `TestAdminRecordingStatusRefreshes` „No node with given id found” — ponów.

## Review Focus

1. **Wyścig limitu.** Równoległe otwarcia podglądu i widza tego samego konta przy 29 sesjach: dokładnie jedna przechodzi (test w B3, oba rodzaje sesji).
6. **Okablowanie.** Pominięte `WithViewers` albo zły adapter portu odmawia każdemu widzowi bez błędu w testach z fake'ami: test na prawdziwym `serve` w B6.
2. **Wyścig pierwszego odtworzenia.** Dwa równoległe `GrantFree` → jeden wiersz, oba bez błędu (test w B2).
3. **Obejście `next`.** Wartość dopisana ręcznie do POST, z `%09`, CR/LF, `/admin`, prefiksem języka domyślnego → przekierowanie na konto (test w B7).
4. **Wyłączenie przełącznika w trakcie.** Odnowienie sesji widza po wyłączeniu → 403 `forbidden`, a ten sam wiersz znów działa po włączeniu (testy w B2 i B4).
5. **Pomieszanie sesji.** Sesja `preview` na trasie widza, sesja `viewer` na trasie podglądu, samo ciasteczko panelu na trasie widza → 403/403/401 (testy w B4 i B6).

---

### Task B1: Przełącznik „darmowy” w katalogu

**Files:**
- Create: `migrations/00012_free_for_viewers.sql`
- Modify: `internal/catalog/domain/edit.go`, `internal/catalog/app/editor.go`, `internal/catalog/adapters/postgres/admin.go`, `queries/admin.sql`, `queries/catalog.sql`, `internal/catalog/adapters/seed/seed.go`, `internal/catalog/adapters/adminweb/adminweb.go`, `web/admin/pages/title_edit.html`, `web/admin/locales/{pl,en}.yaml`, `cmd/vod/main.go`
- Test: `internal/catalog/adapters/postgres/admin_test.go`, `internal/catalog/app/editor_test.go`, `internal/catalog/adapters/adminweb/adminweb_test.go`, `internal/catalog/adapters/seed/seed_test.go` (albo test importu w postgres)

**Interfaces:**
- Produces: kolumna `titles.free_for_viewers boolean NOT NULL DEFAULT false`; `domain.AdminTitle.FreeForViewers bool`; `AdminRepository.SetFree(ctx, id string, version int, free bool) error` (zmiana bumpuje wersję, przez `r.change`, bez zdarzenia); `(*Editor).SetFree(ctx, id string, version int, free bool) error`; trasy `POST /admin/titles/{id}/free` i `/admin/titles/{id}/not-free`; `adminweb.Deps.ViewerAccounts bool`; seed `free_for_viewers` (yaml).

- [ ] **Step 1: Testy**
  - `TestAdminRepo_SetFree`: `SetFree(true)` → `Get` ma `FreeForViewers` i wersję +1; stara wersja → `domain.ErrVersionConflict`.
  - `TestEditor_SetFree` (fake repo): przekazuje id, wersję, wartość.
  - adminweb: `TestTitleEdit_FreeToggle` — formularz z wersją → 303 z flashem `free` / `not_free`; konflikt wersji → strona konfliktu jak przy publikacji; przy `ViewerAccounts: false` strona edycji zawiera notkę `titles.free_needs_accounts`, przy `true` nie.
  - seed: nowy tytuł z `free_for_viewers: true` jest darmowy; ponowny import z `false` nie zmienia wartości ustawionej w panelu.
- [ ] **Step 2: Uruchom i oczekuj FAIL** (`go test ./internal/catalog/...`): brak pól i metod.
- [ ] **Step 3: Implementacja.** Migracja z `-- +goose Down` (`DROP COLUMN`); `AdminSetFree` w `admin.sql`, kolumna w odczytach `AdminList`/`AdminGet`; `UpsertTitle` wstawia `free_for_viewers` tylko w `VALUES` (bez `DO UPDATE`); handler wzorem `setPublished`; sekcja w `title_edit.html` pod publikacją: plakietka „Darmowy dla zalogowanych” / „Bez darmowego dostępu”, przycisk przełączenia, notka przy wyłączonych kontach. Teksty pl/en. `make sqlc`.
- [ ] **Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `feat(catalog): [S5] przełącznik „darmowy dla zalogowanych widzów”`.

### Task B2: Moduł entitlement

**Files:**
- Create: `migrations/00013_entitlements.sql`, `internal/entitlement/domain/entitlement.go`, `internal/entitlement/app/service.go`, `internal/entitlement/adapters/postgres/{postgres.go,queries/entitlement.sql,gen/…}`, wpis w `sqlc.yaml`
- Test: `internal/entitlement/app/service_test.go`, `internal/entitlement/adapters/postgres/postgres_test.go`

**Interfaces:**
- Produces: tabela `entitlements (id uuid PK, account_id uuid NOT NULL REFERENCES users ON DELETE RESTRICT, title_id uuid NOT NULL REFERENCES titles ON DELETE RESTRICT, source text NOT NULL CHECK (source IN ('free_offer','admin')), created_at timestamptz NOT NULL DEFAULT clock_timestamp(), expires_at timestamptz NULL)` + unikalny indeks częściowy + zwykły indeks `(account_id, title_id)` (dla `Valid`, który pyta o każde źródło); `app.Service` z `NewService(repo Repository, now func() time.Time)`:
  - `GrantFree(ctx, accountID, titleID string) error`
  - `CanWatch(ctx, accountID, titleID string) (bool, error)`
  - `MayWatch(ctx, accountID, titleID string) (bool, error)`
- `app.Repository`: `GrantFreeIfFree(ctx, accountID, titleID string) error` (jedno `INSERT … SELECT … WHERE free_for_viewers ON CONFLICT … DO NOTHING`), `Valid(ctx, accountID, titleID string, now time.Time) (bool, error)` (wiersz bez terminu albo z przyszłym, a `free_offer` tylko przy `free_for_viewers`), `TitleFree(ctx, titleID string) (bool, error)`. Nieprawidłowy UUID → `false, nil`.

- [ ] **Step 1: Testy** (postgres, prawdziwa baza):
  - `TestGrantFree_OnceEvenInParallel`: 8 gorutyn `GrantFree` → `count(*) = 1`, wszystkie bez błędu.
  - `TestGrantFree_NotFreeInsertsNothing`.
  - `TestCanWatch_FollowsSwitch`: grant, `CanWatch` true; `free_for_viewers = false` → false; z powrotem true → true; `count(*)` stale 1.
  - `TestCanWatch_ExpiredRow`: wiersz `admin` z `expires_at` w przeszłości → false; w przyszłości → true; bez terminu na niedarmowym tytule → true.
  - `TestMayWatch_NoRowNoWrite`: darmowy bez wiersza → true i `count(*) = 0`; niedarmowy bez wiersza → false.
  - `TestDelete_Restricted`: `DELETE FROM titles` i `DELETE FROM users` z wierszem prawa → błąd naruszenia klucza.
- [ ] **Step 2: FAIL** (pakiety nie istnieją).
- [ ] **Step 3: Implementacja.** `MayWatch` = `Valid` albo `TitleFree`. Dokumenty pakietów zostają.
- [ ] **Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `feat(entitlement): [S5] prawo do oglądania darmowego tytułu`.

### Task B3: Atomowy limit sesji

**Files:**
- Modify: `internal/playback/app/ports.go`, `service.go`, `internal/playback/adapters/postgres/postgres.go`, `queries/playback.sql`
- Test: `internal/playback/app/service_test.go`, `internal/playback/adapters/postgres/postgres_test.go`

**Interfaces:**
- Produces: `Sessions.CreateLimited(ctx, s domain.Session, since time.Time, max int) error` — jedna transakcja: `pg_advisory_xact_lock(3, hashtext(account_id))`, `count(*)` od `since`, przy `>= max` błąd `app.ErrLimit`, inaczej `INSERT`. `CountSince` i `Create` znikają z portu (zostają, jeśli używa ich coś poza `StartPreview` — sprawdź `grep`). `StartPreview` używa `CreateLimited`.

- [ ] **Step 1: Testy**
  - postgres `TestCreateLimited_Parallel`: 29 sesji w ostatniej godzinie (mieszanka `preview` i `viewer`), 6 równoległych `CreateLimited(max 30)`, po 3 każdego rodzaju → dokładnie 1 bez błędu, 5 × `ErrLimit`; sesje starsze niż godzina się nie liczą.
  - app: istniejące `TestStartPreview` przechodzi na fake z `CreateLimited` (31. → `ErrLimit`).
- [ ] **Step 2: FAIL. Step 3: Implementacja** (`make sqlc`). **Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `fix(playback): [S5] limit nowych sesji liczony atomowo`.

### Task B4: Sesja widza w playback

**Files:**
- Modify: `internal/playback/app/ports.go`, `service.go`, `internal/playback/adapters/postgres/postgres.go`, `queries/playback.sql`
- Test: `internal/playback/app/service_test.go`, `internal/playback/adapters/postgres/postgres_test.go`

**Interfaces:**
- Consumes: `CreateLimited` (B3); semantyka `MayWatch`/`GrantFree`/`CanWatch` (B2).
- Produces:
  - porty `Titles { Published(ctx, titleID string) (bool, error) }` (postgres: `titles.published`, nieznany i zły UUID → false) i `Access { MayWatch, GrantFree, CanWatch }` (sygnatury jak w B2);
  - `(*Service).WithViewers(t Titles, a Access) *Service`; bez niego wszystko dla widza → `ErrForbidden`;
  - `type Reason string` ze stałymi `ReasonOK`, `ReasonNotFound`, `ReasonNoRecording`, `ReasonNoAccess`; `(*Service).WatchGate(ctx, accountID, titleID string) (Reason, error)` — kolejność: `Published` → `Playing` (puste → no_recording) → `MayWatch`; wewnętrznie `gate(…) (gateResult{Reason; AssetID, Dir string}, error)`, którego `StartViewer` używa, żeby nagranie i katalog sesji pochodziły z tego samego odczytu co decyzja;
  - `ErrNotFound` (nowy); `(*Service).StartViewer(ctx, accountID, titleID string) (Grant, error)`: `WatchGate` (not_found → `ErrNotFound`, no_recording → `ErrNoRecording`, no_access → `ErrForbidden`), `GrantFree`, `CanWatch` (false → `ErrForbidden`), sesja `KindViewer` przez `CreateLimited`;
  - `Renew` dla `KindViewer` dodatkowo: `Published` i `CanWatch` (false → `ErrForbidden`) przed sprawdzeniem nagrania.
- [ ] **Step 1: Testy** (app, fake'i):
  - `TestWatchGate_Reasons`: nieopublikowany → not_found; bez nagrania → no_recording; `MayWatch` false → no_access; reszta → ok.
  - `TestStartViewer_GrantsThenChecks`: kolejność wywołań fake'a `GrantFree` → `CanWatch`; sesja `viewer` z bieżącym nagraniem i katalogiem.
  - `TestStartViewer_Errors`: mapowanie powodów na błędy; `CanWatch` false po `GrantFree` → `ErrForbidden`.
  - `TestRenew_ViewerChecksAccess`: `CanWatch` false → `ErrForbidden`; nieopublikowany → `ErrForbidden`; okres łaski jak dotąd (zastąpione nagranie podpisuje stare).
  - `TestViewer_WithoutWithViewersForbidden`.
  - postgres `TestTitles_Published`.
- [ ] **Step 2: FAIL. Step 3: Implementacja. Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `feat(playback): [S5] sesja widza dla darmowego tytułu`.

### Task B5: Kontekst widza i strażnik JSON

**Files:**
- Create: `internal/platform/viewer/viewer.go`
- Modify: `internal/identity/adapters/web/web.go` (albo `viewer.go`)
- Test: `internal/platform/viewer/viewer_test.go`, `internal/identity/adapters/web/*_test.go`

**Interfaces:**
- Produces: `viewer.Principal{ID, Email string}`, `viewer.With(ctx, Principal) context.Context`, `viewer.From(ctx) (Principal, bool)`; `(*identityweb.Web).RequireViewerJSON(next http.Handler) http.Handler` — ciasteczko widza → `Svc.Authenticate(…, domain.ScopeViewer)`; brak, nieważne, konto zablokowane, samo ciasteczko panelu → 401 `{"error":"auth"}` z `Cache-Control: no-store`; nieważne ciasteczko widza jest kasowane, jak w strażniku panelu.
- [ ] **Step 1: Testy:** `TestRequireViewerJSON`: bez ciasteczka, z ciasteczkiem panelu, z sesją konta zablokowanego → 401 JSON (nieważne ciasteczko widza skasowane w odpowiedzi); z sesją widza → `next` dostaje `viewer.From` z id i e-mailem.
- [ ] **Step 2: FAIL. Step 3: Implementacja. Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `feat(identity): [S5] strażnik sesji widza dla tras JSON`.

### Task B6: Trasy widza i okablowanie

**Files:**
- Modify: `internal/playback/adapters/web/web.go`, `cmd/vod/playback.go`, `cmd/vod/main.go`, `deploy/README.md`
- Test: `internal/playback/adapters/web/web_test.go`, `cmd/vod/*_test.go` (test montowania)

**Interfaces:**
- Consumes: `StartViewer`, `Renew(KindViewer)`, `WithViewers` (B4); `RequireViewerJSON`, `viewer.From` (B5); entitlement `app.Service` (B2).
- Produces: `Service` w web z `StartViewer`; `(*Web).ViewerRoutes(r chi.Router)` — `POST /watch/{title_id}/stream`, `POST /watch/sessions/{sid}/renew` za `SameOrigin`; `errorCode`: `ErrNotFound` → 404 `not_found`; `web.NotFoundJSON http.Handler` (404 `{"error":"not_found"}`, `no-store`); w `serve`: `/watch` jako podrouter z `NotFound` i `MethodNotAllowed` = `NotFoundJSON` w obu trybach; przy włączonych `viewer_accounts` i playback w nim `RequireViewerJSON` + `ViewerRoutes`, inaczej sam `NotFoundJSON`; `newPlayback` dostaje usługę entitlement i robi `WithViewers`.
- [ ] **Step 1: Testy**
  - web: otwarcie i odnowienie → JSON jak podgląd, `no-store`; błędy → kody i nazwy z Global Constraints; obce pochodzenie → 403; sesja `viewer` na trasie podglądu i `preview` na trasie widza → 403 (sprawdza usługa; test na prawdziwym `app.Service` z fake'ami).
  - `cmd/vod` `TestWatchRoutes_AccountsOff`: router z `viewer_accounts: false` → `GET` i `POST /watch/x/stream` → 404 `{"error":"not_found"}` (nie 405); z włączonymi kontami nieznana ścieżka i zła metoda pod `/watch/` → też 404 JSON.
  - `cmd/vod` `TestWatch_WiredEndToEnd` (prawdziwa baza, router `serve` z prawdziwymi adapterami, gotowe nagranie wstawione SQL-em): z ciasteczkiem widza na darmowym tytule otwarcie → 200, w bazie wiersz `free_offer` i sesja `viewer`; po wyłączeniu przełącznika odnowienie → 403 `forbidden`; po włączeniu znów 200.
- [ ] **Step 2: FAIL. Step 3: Implementacja.** README: przełącznik „darmowy” działa tylko przy `viewer_accounts`; zostaw go wyłączonego do wersji ze stroną odtwarzacza (3c); kolejność wdrożenia i wycofania binarki i motywu z Global Constraints, z linią o starym formularzu logowania pomijającym `next`.
- [ ] **Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `feat(playback): [S5] trasy sesji widza`.

### Task B7: Logowanie z powrotem

**Files:**
- Create: `migrations/00014_login_next.sql`
- Modify: `internal/platform/theme/engine.go`, `internal/identity/app/service.go`, `internal/identity/adapters/postgres/{postgres.go,queries/identity.sql}`, `internal/identity/adapters/web/viewer.go`, `themes/polonia/pages/login.html`, `web/themes/default/pages/login.html`, `internal/platform/theme/viewmodel.go` (`LoginVM.Next`), `docs/theme-contract.md` (trasa `watch` w `url`, pole `LoginVM.Next`)
- Test: `internal/platform/theme/engine_test.go`, `internal/identity/app/service_test.go`, `internal/identity/adapters/postgres/*_test.go`, `internal/identity/adapters/web/*_test.go`, `e2e/identity_test.go`

**Interfaces:**
- Produces:
  - theme: trasa `watch` (1 argument) w `Path` → `<prefiks>/catalog/<slug>/watch`; `(*Engine).MatchWatch(raw string) (locale, slug string, ok bool)` — reguły `next` z Global Constraints, wzorzec sluga skopiowany do pakietu theme (bez importu modułu katalogu) z testem przypinającym go do `catalog/domain.ValidSlug`; adres z zapytaniem, fragmentem albo końcowym `/` odrzucany;
  - `login_links.next text NULL`; repo `InsertLink(…, next string)`, `ConsumeLink(…) (email, next string, err error)`;
  - `(*Service).RequestLinkTo(ctx, email string, scope domain.Scope, ip string, loc Locale, next string) error` (`RequestLink` woła ją z `""`; dla zakresu `admin` `next` jest pomijany); `(*Service).ConsumeLinkNext(ctx, token string, scope domain.Scope) (session string, user domain.User, next string, err error)` (`ConsumeLink` woła ją i pomija `next`);
  - formularz widza: `?next=` → `LoginVM.Next` (tylko po `MatchWatch`) → ukryte pole; POST: `MatchWatch` przed zapisem; po potwierdzeniu: `MatchWatch` na zapisanym i przekierowanie na `Path(loc, "watch", slug)`, inaczej konto.
- [ ] **Step 1: Testy**
  - `TestMatchWatch`: `/catalog/wesele/watch`, `/en/catalog/wesele/watch` (gdy `en` nie jest domyślny) → ok; odrzucone: `/pl/catalog/wesele/watch` przy domyślnym `pl`, `//evil.example`, `/%09/evil.example`, `"/\t/evil.example"`, `"/catalog/x/watch\r\n"`, `https://evil.example/catalog/x/watch`, `/\\evil`, `/admin/titles`, `/catalog/wesele`, `/catalog/Bad_Slug/watch`, `/catalog/wesele/watch?x=1`, `/catalog/wesele/watch#x`, `/catalog/wesele/watch/`, ciąg 513 znaków; `TestWatchSlugMatchesCatalog` (w pakiecie spoza `internal/platform`, np. `cmd/vod`): te same próbki slugów dają ten sam wynik w obu wzorcach.
  - identity app i postgres: `next` zapisany i zwrócony przy potwierdzeniu; link wygasły albo użyty → `ErrInvalidLink`, `next` pusty; `RequestLinkTo` z zakresem `admin` nie zapisuje `next`.
  - web: GET z dobrym `next` → ukryte pole; ze złym → bez pola; POST z `next` dopisanym ręcznie (bez GET) → zapisany tylko po `MatchWatch`; zły e-mail → formularz z błędem i zachowanym `next`; potwierdzenie → 303 na stronę odtwarzacza; zapisany `next` sfałszowany w bazie (`UPDATE login_links SET next = '//evil.example'`) → 303 na konto.
  - e2e `TestViewerSignsInAndReturns`: konta włączone; wejście na `/account/login?next=/catalog/wesele/watch`, logowanie linkiem z maila otwartym w nowym kontekście przeglądarki → adres końcowy `/catalog/wesele/watch` (strona 404, bo 3c jeszcze nie ma: sprawdzany adres, nie treść).
- [ ] **Step 2: FAIL. Step 3: Implementacja** (`make sqlc`, oba motywy dostają ukryte pole `next`, gdy `.Next` niepuste).
- [ ] **Step 4: PASS i `make check`.**
- [ ] **Step 5: Commit:** `feat(identity): [S5] powrót na stronę odtwarzacza po logowaniu`.

**Koniec PR 3a:** przegląd całej gałęzi i PR do `main`.
