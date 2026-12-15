# Wdrożenie

Binarka `vod` ma tryby `serve`, `worker`, `migrate`, `doctor`, `theme:*`. Potrzebuje PostgreSQL 18 i nginx.

## Docker Compose

```bash
cd deploy/docker
mkdir -p themes            # motyw instalacji (opcjonalnie; pusty = motyw default)
VOD_BASE_URL=http://localhost:8080 VOD_HTTP_PORT=8080 docker compose up --build -d
curl localhost:8080/readyz
```

- `migrate` uruchamia się raz przed `vod` i `worker`.
- Hasło bazy: `POSTGRES_PASSWORD`; nazwa serwisu: `VOD_SITE_NAME`.
- Katalog `themes/` jest nałożony na motyw `default`. Zawartość plików w `themes/static/` jest serwowana od razu, ale adres z hashem (`?v=`) liczy się przy starcie, więc po każdej zmianie motywu (static i szablony) zrób `docker compose restart vod`; bez tego przeglądarka może trzymać starą wersję. Szybki podgląd bez restartu: `vod theme:preview` albo `VOD_LIVE_ASSETS=1` dla `serve` (tylko dev; hash liczony przy każdym renderze).
- Logowanie: pierwszego administratora tworzy `docker compose run --rm vod admin:create jan@example.pl` (opcja `--role editor`; polecenie jest idempotentne i nie wysyła maila). Potem `/admin/login`: podaj e-mail, a link przyjdzie mailem. Dev i staging: `COMPOSE_PROFILES=mailpit VOD_SMTP_ADDR=mailpit:1025 VOD_SMTP_TLS=none docker compose up -d`; skrzynka Mailpit jest pod `http://127.0.0.1:8025` (tylko loopback, bez logowania: z innej maszyny przez tunel SSH). Produkcja: własny przekaźnik (`VOD_SMTP_*`, `VOD_SMTP_TLS=starttls` lub `tls`; hasło wymaga szyfrowania), bez profilu `mailpit`. Bez `VOD_SMTP_ADDR` maile z linkami logowania trafiają tylko do logu (lokalny dev); `serve` odmawia startu, gdy `VOD_BASE_URL` nie wskazuje na tę maszynę (`localhost`, `127.0.0.1`, `::1`), a SMTP nie ma; staging w sieci lokalnej też potrzebuje SMTP (np. Mailpit), bo link w logu loguje każdego, kto log czyta. Po zmianie schematu migracji `00003` (jeszcze niewydanej) zresetuj lokalną bazę dev. Jeśli ustawisz tylko `VOD_SMTP_ADDR=mailpit:1025`, pamiętaj o `VOD_SMTP_TLS=none` (domyślnie `starttls`; błąd wysyłki widać tylko w logu). Limity logowania na godzinę: 5 na parę e-mail+IP, 20 na IP (IPv6 po /64) i 20 na adres e-mail widza; logowanie admina nie ma limitu per adres (obcy nie zablokują administratora), a świeży niewykorzystany link do tego samego adresu w ciągu 2 minut zastępuje kolejny mail (bez spamu, każdy link działa dla tego, kto go ma). Wygasłe linki, sesje i stare wpisy limitów czyści co godzinę worker.
- Konta widza: `VOD_VIEWER_ACCOUNTS=true` włącza `/account/login` i link „Konto” w motywie; domyślnie wyłączone (goście, konta-kadłuby tworzone w tle przy zakupie lub kodzie). Za nginx adres klienta do limitów bierze się z `X-Real-IP` (ufamy mu tylko, gdy połączenie przychodzi z `VOD_TRUSTED_PROXIES` (lista CIDR lub adresów, `none` = nikomu, wielkość liter bez znaczenia; domyślnie loopback i sieci prywatne); aplikacji nie wystawiaj bezpośrednio do sieci, w której klienci mogą ustawić ten nagłówek). Za CDN lub drugim proxy skonfiguruj w nginx moduł `real_ip` (`set_real_ip_from` adresy CDN, `real_ip_header`), żeby `X-Real-IP` niósł adres klienta, a nie proxy; inaczej wszyscy dzielą jeden limit IP. nginx łącz z aplikacją po TCP, nie przez gniazdo Unix: bez adresu IP połączenia nagłówek nie jest brany pod uwagę i cała strona dzieli jeden limit IP (20 linków na godzinę i budżet 1 prośby na sekundę). Gdy brakuje miejsca w puli maili, sprawdzanie limitów jest przeciążone albo jeden adres IP wysyła więcej niż 5 próśb naraz (potem 1 na sekundę, osobno dla widza i admina), formularz logowania odpowiada 503 z `Retry-After` (niezależnie od podanego adresu). Budżet na IP jest liczony w każdym procesie `vod serve` osobno (dwie repliki = dwa razy większy budżet). Przed aplikacją nginx przepuszcza najwyżej 10 wysłań formularza logowania na minutę z jednego adresu (zapas 10; `/admin/login`, `/account/login`, `/en/account/login`), powyżej 429 z tym samym komunikatem i `Retry-After` (`deploy/nginx/vod.conf`, strefa `vod_login`); pozostałe POST-y, w tym formularze panelu, nie są ograniczane. nginx liczy adresy IPv6 w całości, więc klient z własną siecią /64 omija ten limit; zostaje budżet aplikacji, liczony per /64. Pula połączeń z bazą ma domyślnie 10 połączeń na proces; inną wartość ustawisz parametrem `pool_max_conns` w `VOD_DATABASE_URL` (zostaw wyraźnie więcej niż 4, bo tyle zajmuje naraz sprawdzanie limitów logowania). Każdy proces (`serve`, `worker`, polecenia CLI) ma własną pulę: `max_connections` Postgresa (domyślnie 100, w małych planach zarządzanych często 25) musi pomieścić ich sumę.
- Diagnostyka: `docker compose exec vod vod doctor`.
- Katalog: pliki zdjęć w `media/` (serwowane pod `/media/` bezpośrednio przez nginx; symlinki odrzucane), seed YAML w `seed/` (wzór: `deploy/seed.example.yaml`). Import (idempotentny, po `migrate`): `docker compose run --rm vod media:import /srv/vod/seed/catalog.yaml`. Publiczny adres do canonical/OG/sitemap: `VOD_BASE_URL` jest w compose wymagany (lokalnie `http://localhost:8080`, na stagingu i produkcji prawdziwy adres); bez niego `docker compose` się nie uruchomi.
- Import usuwa i zapisuje od nowa tłumaczenia, zdjęcia i twórców tytułów z pliku oraz skład kolekcji z pliku; rekordów spoza pliku nie rusza.

- Worker: po SIGTERM czeka do `VOD_SHUTDOWN_TIMEOUT` (domyślnie 30 s, min. 1 s) na trwające joby, potem do 5 s na anulowanie. Najgorszy czas zatrzymania to timeout + 5 s; `stop_grace_period` (compose, 45 s) i `TimeoutStopSec` (systemd, 50 s) muszą go przewyższać z zapasem. Przy zmianie timeoutu zmień oba (test w repo pilnuje wartości domyślnych).
- Kod wyjścia workera po SIGTERM: 0, gdy joby się skończyły; ≠0, gdy trzeba je było anulować. Restart po takim kodzie wyjścia nastąpi tylko przy awarii lub zabiciu procesu z zewnątrz (`restart: unless-stopped` / `Restart=on-failure`); zwykłe `docker stop` i `systemctl stop` nie restartują workera. Anulowane joby wrócą przez retry River. `vod doctor` wypisuje najgorszy czas zatrzymania do porównania z limitami.

## systemd

1. Zainstaluj binarkę w `/usr/local/bin/vod`, utwórz użytkownika `vod`.
2. Skopiuj `config.example.yaml` do `/etc/vod/vod.yaml`; utwórz `/etc/vod/vod.env` z `VOD_CONFIG=/etc/vod/vod.yaml` (oraz sekretami, np. `VOD_DATABASE_URL`).
3. `cp systemd/*.service /etc/systemd/system/ && systemctl enable --now vod vod-worker`.
4. nginx: `nginx/vod.conf` (w `upstream` zmień serwer na `127.0.0.1:8080`, `root` w `/static/` na katalog motywu).

## TLS

`nginx/vod.conf` ma miejsce na blok `listen 443 ssl` z certyfikatami operatora. Certyfikaty i domena zależą od serwera (staging: Task 8).
