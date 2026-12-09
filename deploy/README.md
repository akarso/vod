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
- Katalog `themes/` jest nałożony na motyw `default`. Zmiany w `themes/static/` działają od razu; zmiany szablonów po `docker compose restart vod`.
- Diagnostyka: `docker compose exec vod vod doctor`.

- Worker: po SIGTERM czeka do `VOD_SHUTDOWN_TIMEOUT` (domyślnie 30 s) na trwające joby. `stop_grace_period` (compose) i `TimeoutStopSec` (systemd) muszą być większe; przy zmianie timeoutu zmień oba.

## systemd

1. Zainstaluj binarkę w `/usr/local/bin/vod`, utwórz użytkownika `vod`.
2. Skopiuj `config.example.yaml` do `/etc/vod/vod.yaml`; utwórz `/etc/vod/vod.env` z `VOD_CONFIG=/etc/vod/vod.yaml` (oraz sekretami, np. `VOD_DATABASE_URL`).
3. `cp systemd/*.service /etc/systemd/system/ && systemctl enable --now vod vod-worker`.
4. nginx: `nginx/vod.conf` (w `upstream` zmień serwer na `127.0.0.1:8080`, `root` w `/static/` na katalog motywu).

## TLS

`nginx/vod.conf` ma miejsce na blok `listen 443 ssl` z certyfikatami operatora. Certyfikaty i domena zależą od serwera (staging: Task 8).
