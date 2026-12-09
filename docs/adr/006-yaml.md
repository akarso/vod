# ADR-006: Biblioteka YAML

**Status:** zaakceptowany 2026-12-09.

- **Wybór:** `go.yaml.in/yaml/v3` — oficjalna, utrzymywana kontynuacja `gopkg.in/yaml.v3` (które jest zarchiwizowane). Ten sam API.
- **Po co:** `config` (plik), `theme.yaml`, pliki `locales/*.yaml`.
- **Czym zastąpić:** własny parser nie wchodzi w grę; alternatywa `goccy/go-yaml` (większa, więcej zależności).
- **Oszczędność:** kilkaset linii parsera i cały zakres YAML-a, który operatorzy już znają.
