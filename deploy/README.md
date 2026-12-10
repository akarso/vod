# Wdrożenie

Binarka `vod` ma tryby `serve`, `worker`, `migrate`, `doctor`, `theme:*`. Potrzebuje PostgreSQL 18 i nginx.

## Docker Compose

```bash
cd deploy/docker
mkdir -p themes            # motyw instalacji (opcjonalnie; pusty = motyw default)
VOD_HTTP_PORT=8080 docker compose up --build -d
curl localhost:8080/readyz
```

- `migrate` uruchamia się raz przed `vod` i `worker`.
- Hasło bazy: `POSTGRES_PASSWORD`; nazwa serwisu: `VOD_SITE_NAME`.
- Katalog `themes/` jest nałożony na motyw `default`. Zawartość plików w `themes/static/` jest serwowana od razu, ale adres z hashem (`?v=`) liczy się przy starcie, więc po każdej zmianie motywu (static i szablony) zrób `docker compose restart vod`; bez tego przeglądarka może trzymać starą wersję. Szybki podgląd bez restartu: `vod theme:preview`.
- Diagnostyka: `docker compose exec vod vod doctor`.

- Worker: po SIGTERM czeka do `VOD_SHUTDOWN_TIMEOUT` (domyślnie 30 s, min. 1 s) na trwające joby, potem do 5 s na anulowanie. Najgorszy czas zatrzymania to timeout + 5 s; `stop_grace_period` (compose, 45 s) i `TimeoutStopSec` (systemd, 50 s) muszą go przewyższać z zapasem. Przy zmianie timeoutu zmień oba (test w repo pilnuje wartości domyślnych).
- Kod wyjścia workera po SIGTERM: 0, gdy joby się skończyły; ≠0, gdy trzeba je było anulować. Przy `restart: unless-stopped` / `Restart=on-failure` zewnętrzny SIGTERM z anulowaniem jobów kończy się restartem workera (joby wrócą przez retry River).

## systemd

1. Zainstaluj binarkę w `/usr/local/bin/vod`, utwórz użytkownika `vod`.
2. Skopiuj `config.example.yaml` do `/etc/vod/vod.yaml`; utwórz `/etc/vod/vod.env` z `VOD_CONFIG=/etc/vod/vod.yaml` (oraz sekretami, np. `VOD_DATABASE_URL`).
3. `cp systemd/*.service /etc/systemd/system/ && systemctl enable --now vod vod-worker`.
4. nginx: `nginx/vod.conf` (w `upstream` zmień serwer na `127.0.0.1:8080`, `root` w `/static/` na katalog motywu).

## TLS

`nginx/vod.conf` ma miejsce na blok `listen 443 ssl` z certyfikatami operatora. Certyfikaty i domena zależą od serwera (staging: Task 8).
