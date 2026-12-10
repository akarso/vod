# ADR-007: River jako kolejka i outbox

**Status:** zaakceptowany 2026-12-09 (wynika z ADR-003).

- **Co daje:** joby w PostgreSQL, wstawianie w tej samej transakcji (`InsertManyTx`), retry, LISTEN/NOTIFY. Bez brokera.
- **Czym zastąpić:** własna tabela outbox + poller (więcej kodu i błędów współbieżności).
- **Użycie:** jeden job `eventbus.deliver` na parę (zdarzenie, handler); idempotencja przez `processed_events` w transakcji handlera.
- **Migracje River:** uruchamiane przez `db.Migrate` razem z goose.
