package eventbus

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/db/gen"
)

// DeliverArgs is the River job that delivers one event to one handler.
type DeliverArgs struct {
	EventID uuid.UUID `json:"event_id"`
	Handler string    `json:"handler"`
}

func (DeliverArgs) Kind() string { return "eventbus.deliver" }

type deliverWorker struct {
	river.WorkerDefaults[DeliverArgs]
	bus *Bus
}

func (w *deliverWorker) Work(ctx context.Context, job *river.Job[DeliverArgs]) error {
	var h Handler
	var eventType string
	w.bus.mu.RLock()
	for _, s := range w.bus.subs {
		if s.name == job.Args.Handler {
			h, eventType = s.handler, s.eventType
			break
		}
	}
	w.bus.mu.RUnlock()
	if h == nil {
		return fmt.Errorf("eventbus: no handler %q registered", job.Args.Handler)
	}
	return db.WithTx(ctx, w.bus.pool, func(tx pgx.Tx) error {
		q := gen.New(tx)
		n, err := q.MarkProcessed(ctx, gen.MarkProcessedParams{EventID: job.Args.EventID, Handler: job.Args.Handler})
		if err != nil {
			return err
		}
		if n == 0 {
			return nil // already processed: duplicate delivery
		}
		row, err := q.GetDomainEvent(ctx, job.Args.EventID)
		if err != nil {
			return fmt.Errorf("eventbus: load event: %w", err)
		}
		if row.Type != eventType {
			return fmt.Errorf("eventbus: event %s has type %q, handler %q wants %q", row.ID, row.Type, job.Args.Handler, eventType)
		}
		return h(ctx, tx, Event{ID: row.ID, Type: row.Type, Payload: row.Payload, OccurredAt: row.OccurredAt})
	})
}

const shutdownTimeout = 30 * time.Second

// Run starts the River workers. When ctx is cancelled it stops fetching and waits
// up to shutdownTimeout for running jobs to finish before cancelling them.
func (b *Bus) Run(ctx context.Context) error {
	workers := river.NewWorkers()
	river.AddWorker(workers, &deliverWorker{bus: b})
	client, err := river.NewClient(riverpgxv5.New(b.pool), &river.Config{
		Queues:            map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 10}},
		Workers:           workers,
		FetchPollInterval: 200 * time.Millisecond,
	})
	if err != nil {
		return fmt.Errorf("eventbus: river client: %w", err)
	}
	// River treats cancelling the Start context as a hard stop, so run it on a
	// context that outlives ctx and stop it gracefully when ctx is done.
	if err := client.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("eventbus: start: %w", err)
	}
	select {
	case <-client.Stopped():
		return nil
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := client.Stop(stopCtx); err != nil {
		// Drain timed out: cancel running jobs; River retries them later.
		_ = client.StopAndCancel(context.Background())
	}
	return nil
}
