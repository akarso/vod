# S4, PR 1: edycja tytułów w panelu (projekt)

Data: 2026-12-22 · Track A (część S4) · Spec nadrzędny: `docs/VOD/ROADMAP.md` §S4 (poza repo)

## Po co

- Dziś tytuły, tłumaczenia i zdjęcia trafiają do katalogu tylko przez import YAML, czyli przeze mnie. Klient musi sam prowadzić katalog.
- S4 jest za duże na jeden PR. Kolejność (uzgodniona): 1) edycja tytułów, 2) upload, 3) encoding, 4) packaging. Ten PR nie zależy od S0.
- Teatry zapowiadają spektakle przed nagraniem („od 1 marca”). Klient chce stanu **„wkrótce”**: tytuł opublikowany w katalogu, zanim jest wideo.

## Cele

- Admin i redaktor (`editor`) widzą listę wszystkich tytułów (szkice i opublikowane), tworzą i edytują tytuł, publikują i wycofują.
- Pola: slug, rok, czas trwania, nazwa i opis w każdym języku motywu. (`kind` zostaje w bazie z wartością domyślną `performance`; motyw go nie używa, więc formularz go nie pokazuje: decyzja autora, bez wymyślania listy rodzajów.)
- Zdjęcia: wgranie, „ustaw jako pierwsze”, usunięcie; pierwsze zdjęcie to kadr karty i hero w motywie `polonia`.
- Publikacja i wycofanie zapisują zdarzenia `TitlePublished` / `TitleUnpublished` w tej samej transakcji (ADR-003).

## Poza zakresem

- Edycja twórców (credits) i kolekcji: dalej tylko import; osobny PR później.
- Etykieta „Wkrótce” w motywie i blokada odtwarzania bez wideo: S5 (dziś żaden tytuł nie ma wideo, więc etykieta stałaby na wszystkich).
- Upload wideo, encoding, `AssetReady`: kolejne PR-y S4.
- Wybór wyróżnionego tytułu, osobne pole zajawki: później (zostaje reguła „najnowszy ze zdjęciem”).
- Usuwanie tytułów (twarde): poza zakresem; tytuł można wycofać do szkicu.

## Antycele

- Cicha utrata zmian, gdy dwie osoby edytują ten sam tytuł.
- Zmiana adresu opublikowanego tytułu (psuje udostępnione linki i SEO).
- Pliki z sieci zapisane pod nazwą od użytkownika albo serwowane bez sprawdzenia typu.
- Panel zależny od JS: formularze działają bez JS (Alpine tylko do drobiazgów).

## Ograniczenia

- Hexagonal: reguły w `catalog/domain`, przypadki użycia w `catalog/app`, zapis w `catalog/adapters/postgres`, HTTP w nowym `catalog/adapters/adminweb` (lub w istniejącym adapterze web katalogu w osobnym pliku; decyzja wykonawcy, byle trasy panelu były oddzielone od publicznych).
- Panel: `html/template` + Alpine, szablony w `web/admin/pages`, renderer `platform/admin`, język panelu = `default_locale`. Trasy pod `/admin/titles…` za `RequireAdmin` z modułu identity (jak dashboard).
- POST-y: istniejący middleware `sameOrigin` (Origin/Sec-Fetch-Site), jak formularze logowania; po zapisie przekierowanie 303 (PRG).
- Kontrakt motywu bez zmian: widz widzi tylko opublikowane tytuły, jak dziś.
- Zdarzenia przez `eventbus.Bus.Publish(ctx, tx, evt)` w transakcji `db.WithTx`.

## Podejście

Jedno sensowne: panel SSR z formularzami, warstwy jak w reszcie modułów. Odrzucone: panel jako SPA na JSON API z Alpine (wbrew ADR-001/005, nic nie daje przy prostych formularzach); osobny moduł „admin catalog” z własną tabelą (dublowałby model katalogu).

## Decyzje

### Stan „wkrótce”

- Bez nowego statusu. `published` zostaje jedynym przełącznikiem widoczności. „Wkrótce” = opublikowany tytuł bez gotowego wideo; „do obejrzenia” = opublikowany z gotowym wideo (pojawi się w S5).
- Publikacja **nie** wymaga wideo. Roadmapa („publikacja tylko gdy `AssetReady`”) zmienia się na „odtwarzanie tylko gdy `AssetReady`” (aktualizacja ROADMAP w tym PR).

### Reguły tytułu (`catalog/domain`)

- Slug: istniejąca reguła `ValidSlug`; unikalny (konflikt → komunikat przy polu). Przy tworzeniu podpowiadany z polskiej nazwy (transliteracja ą→a, ł→l itd.), edytowalny. **Slug można zmienić tylko w tytule, który nigdy nie był opublikowany** (decyzja autora: wycofanie do szkicu i zmiana adresu też psułyby udostępnione linki). Nowa kolumna `titles.first_published_at timestamptz NULL`, ustawiana przy pierwszej publikacji; migracja wypełnia ją `now()` dla tytułów już opublikowanych. Gdy ustawiona: pole tylko do odczytu, serwer odrzuca zmianę.
- Nazwa w języku domyślnym wymagana (1–200 znaków); pozostałe języki opcjonalne (pusta nazwa = brak tłumaczenia, strona pokazuje całość w języku domyślnym, jak dziś). Opis do 5000 znaków.
- Rok: 0 (nieznany) albo 1900…(bieżący rok + 2). Czas: 0 albo 1…600 minut.
- Publikacja wymaga nazwy w języku domyślnym (zawsze spełnione po walidacji). Nic więcej.

### Współbieżność

- Każdy tytuł ma `version int` (nowa kolumna, start 1). Formularz niesie wersję w ukrytym polu; zapis `UPDATE … WHERE id=$1 AND version=$2`, `version = version+1`. 0 zmienionych wierszy → strona z komunikatem „Ktoś zmienił ten tytuł w międzyczasie. Odśwież i wprowadź zmiany ponownie.” i aktualnymi danymi; wpisane wartości pokazane obok, żeby nie zginęły.
- Publikacja, wycofanie i operacje na zdjęciach też podbijają wersję (to też zmiany tytułu).

### Zdjęcia

- Port w `catalog/app`: `ImageStore` z `Put(ctx, name string, r io.Reader) error` i `Delete(ctx, name string) error`. Adapter: lokalny katalog `VOD_MEDIA_DIR` (zapis przez plik tymczasowy + rename; `os.Root`, jak serwowanie `/media/`). Ten adapter to zalążek portu `Storage` z S4; ogólny port dla wideo powstanie w PR uploadu, gdy będzie wiadomo, czego potrzebuje (bez przedwczesnej abstrakcji).
- Wgranie: `multipart/form-data`, jeden plik na raz, limit 10 MB (`http.MaxBytesReader`), typ z zawartości (`http.DetectContentType`): JPEG, PNG, WebP; inne → komunikat. Nazwa pliku generowana: `titles/<slug-tytułu>/<uuid>.<ext>` (rozszerzenie z wykrytego typu, nie z nazwy pliku).
- Kolejność: kolumna `position` w `title_images` jak dziś; „ustaw jako pierwsze” przenosi zdjęcie na pozycję 0, reszta zachowuje kolejność. Usunięcie: wiersz w transakcji, plik po commicie (błąd usunięcia pliku tylko w logu; sierota na dysku jest niegroźna). **Plik usuwany tylko, gdy leży pod `titles/`** (wgrany z panelu); zdjęcia z importu mogą być współdzielone i wskazywane przez YAML, więc usuwamy tylko powiązanie (decyzja autora).
- Tekst alternatywny: dziś motyw dostaje `Alt` z nazwy tytułu; bez zmian w tym PR.
- Przy liście zdjęć wskazówka: „Pierwsze zdjęcie powinno być poziome, ok. 1920×1080, JPEG do ~400 KB.” Wymiarów nie sprawdzamy (bez dekodowania obrazu w tym PR).
- Gdy media_dir nie jest skonfigurowany: sekcja zdjęć pokazuje komunikat zamiast formularza.

### Strony panelu

- Menu panelu: „Tytuły” (obok pulpitu).
- `/admin/titles`: tabela: nazwa (PL), slug, rok, stan (Szkic / Opublikowany), data ostatniej zmiany; sortowanie: ostatnio zmienione na górze; przycisk „Nowy tytuł”. Bez stronicowania (katalog jednego teatru: dziesiątki, nie tysiące tytułów); wyszukiwanie później.
- `/admin/titles/new`, `/admin/titles/{id}`: formularz (slug, rodzaj, rok, czas, dla każdego języka nazwa + opis), sekcja zdjęć, przyciski „Zapisz”, „Opublikuj” / „Wycofuj do szkicu” (z potwierdzeniem Alpine; bez JS formularz i tak działa), link „Zobacz na stronie” dla opublikowanych.
- Błędy walidacji przy polach (`aria-describedby`), podsumowanie na górze, wpisane wartości zachowane. Komunikat po zapisie („Zapisano”, „Opublikowano”) przez parametr w przekierowaniu.
- Tytuł identyfikowany w panelu przez `id` (uuid), nie slug (slug się zmienia w szkicu).

### Zdarzenia

- `serve` dostaje `eventbus.Bus` (dziś tylko worker). Rejestracja subskrypcji w jednej funkcji wspólnej dla `serve` i `worker`, żeby późniejsi odbiorcy dostali zdarzenia z panelu (decyzja autora; w tym PR lista jest pusta).

- `TitlePublished`, `TitleUnpublished` z payloadem `{title_id, slug, by_user_id}`; zapis w tej samej transakcji co zmiana `published`. Brak subskrybentów w tym PR (audyt w `domain_events`; raporty i cache później).
- Edycja treści nie emituje zdarzeń (nie ma jeszcze odbiorców; `updated_at` wystarcza).

### Dane

- Migracja `00004`: `titles.version int NOT NULL DEFAULT 1`, `titles.first_published_at timestamptz NULL` (wypełniona `now()` dla opublikowanych). `updated_at` już jest, ustawiany przy każdej zmianie.
- Zapytania admina (sqlc) widzą wszystkie tytuły, niezależnie od `published`. Publiczne zapytania bez zmian.
- Cache sitemap (60 s) bez zmian: nowa publikacja pojawi się w sitemap w ciągu minuty.

### Import YAML a panel

- Import nadpisuje tłumaczenia, zdjęcia i twórców tytułów z pliku. W dokumentacji (deploy README): import to jednorazowe załadowanie katalogu; po przejściu na panel nie uruchamiać go z tymi samymi tytułami. Import podbija `version`, żeby otwarty formularz w panelu wykrył zmianę.
- **Import nie zmienia `published` istniejących tytułów** (publikacją rządzi panel i tylko panel zapisuje zdarzenia); nowy tytuł z pliku dostaje `published` z pliku, a przy `true` także `first_published_at` (decyzja autora). Bez zdarzeń z importu: to jednorazowe załadowanie, nie zmiana w działającym serwisie.

### Testy

- Domena: walidacja pól (granice roku, czasu, długości), sluga, transliteracja podpowiedzi.
- App (fake repo + fake ImageStore): tworzenie, edycja, konflikt wersji, zmiana sluga po publikacji odrzucona, publikacja emituje zdarzenie, operacje na zdjęciach.
- Postgres (testdb): zapis z wersją, unikalność sluga, zdarzenie w tej samej transakcji (rollback = brak zdarzenia), kolejność zdjęć.
- HTTP: trasy wymagają admina (303 na logowanie bez sesji), POST bez zgodnego Origin → 403, PRG, błędy walidacji w HTML, upload: za duży plik, zły typ (np. HTML z rozszerzeniem .jpg), poprawny JPEG.
- E2E (chromedp + axe): admin tworzy tytuł, dodaje zdjęcie, publikuje; tytuł widać na stronie publicznej; axe bez naruszeń na liście i formularzu.

### Wdrożenie

- Compose: katalog `media/` zostaje tylko do odczytu; **`media/titles/` montowany do zapisu wyłącznie w `vod` (serve)**, nie w workerze ani migrate (decyzja autora: aplikacja pisze tylko tam, gdzie trafiają zdjęcia z panelu). systemd: `ReadWritePaths=` dla `media/titles` w unit `vod`. Katalog musi należeć do użytkownika aplikacji (instrukcja w README; `doctor` zgłasza brak prawa zapisu).
- nginx: `client_max_body_size 64m` tylko dla trasy wgrywania zdjęć (`/admin/titles/…/images`), reszta zostaje na 1m. (Zmiana po przeglądzie: przy 11m plik powyżej 11 MB dostawał gołą stronę 413 nginx zamiast komunikatu aplikacji przy formularzu.)

### Dokumentacja

- ROADMAP §S4: „publikacja niezależna od wideo (stan „wkrótce”); odtwarzanie tylko gdy `AssetReady`” i podział S4 na 4 PR-y.
- `deploy/README.md`: import jako jednorazowe załadowanie; zdjęcia z panelu trafiają do `media/titles/`.

## Zostawione wykonawcy

- Dokładny układ i style formularza (w stylu istniejącego `admin.css`).
- Czy trasy panelu idą do nowego pakietu `adminweb`, czy do pliku w istniejącym adapterze (rozdzielone od tras publicznych).
- Szczegóły transliteracji podpowiedzi sluga.
- Podział na commity; całość to jeden PR.
