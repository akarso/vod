// Package eventbus implements a transactional outbox on top of River.
//
// Publish stores the event and enqueues one River job per subscriber in the
// caller's transaction, so state change and delivery commit or roll back together.
package eventbus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/akarso/vod/internal/platform/db/gen"
)

// Event is a domain event as stored in domain_events.
type Event struct {
	ID         uuid.UUID
	Type       string
	Payload    json.RawMessage
	OccurredAt time.Time
}

// Handler processes an event inside tx. It must be safe to retry: an error
// rolls back tx (including the processed marker) and River retries the job.
type Handler func(ctx context.Context, tx pgx.Tx, e Event) error

type subscription struct {
	name      string
	eventType string
	handler   Handler
}

// Bus publishes events and runs their subscribers.
type Bus struct {
	pool   *pgxpool.Pool
	clock  func() time.Time
	log    *slog.Logger
	drain  time.Duration         // max wait for running jobs on shutdown
	insert *river.Client[pgx.Tx] // insert-only client used by Publish

	mu   sync.RWMutex
	subs []subscription
}

// New creates a Bus. clock is used to timestamp events that have no OccurredAt.
func New(pool *pgxpool.Pool, clock func() time.Time) (*Bus, error) {
	insert, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		return nil, fmt.Errorf("eventbus: river insert client: %w", err)
	}
	return &Bus{pool: pool, clock: clock, insert: insert, log: slog.Default(), drain: defaultShutdownTimeout}, nil
}

// Subscribe registers a named handler for an event type. Call before Run.
// Names must be unique and non-empty (jobs find their handler by name); a bad name panics.
// Register the same subscriptions in every process (serve and worker), because
// Publish enqueues one job per registered subscriber.
func (b *Bus) Subscribe(name, eventType string, h Handler) {
	if name == "" {
		panic("eventbus: subscriber name must not be empty")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.subs {
		if s.name == name {
			panic("eventbus: duplicate subscriber name " + name)
		}
	}
	b.subs = append(b.subs, subscription{name: name, eventType: eventType, handler: h})
}

// SetShutdownTimeout sets how long Run waits for running jobs after its context is cancelled.
// The process manager's stop timeout (docker stop_grace_period, systemd TimeoutStopSec) must
// exceed WorstCaseStop(d).
func (b *Bus) SetShutdownTimeout(d time.Duration) { b.drain = d }

// SetLogger sets the logger used by Run.
func (b *Bus) SetLogger(l *slog.Logger) { b.log = l }

func (b *Bus) subscribers(eventType string) []subscription {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []subscription
	for _, s := range b.subs {
		if s.eventType == eventType {
			out = append(out, s)
		}
	}
	return out
}

// Publish stores e and enqueues one delivery job per subscriber, in tx.
func (b *Bus) Publish(ctx context.Context, tx pgx.Tx, e Event) error {
	if e.ID == uuid.Nil {
		e.ID = uuid.New()
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = b.clock()
	}
	if e.Payload == nil {
		e.Payload = json.RawMessage(`{}`)
	}
	if err := gen.New(tx).InsertDomainEvent(ctx, gen.InsertDomainEventParams{
		ID: e.ID, Type: e.Type, Payload: e.Payload, OccurredAt: e.OccurredAt,
	}); err != nil {
		return fmt.Errorf("eventbus: store event: %w", err)
	}
	subs := b.subscribers(e.Type)
	if len(subs) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(subs))
	for i, s := range subs {
		params[i] = river.InsertManyParams{Args: DeliverArgs{EventID: e.ID, Handler: s.name}}
	}
	if _, err := b.insert.InsertManyTx(ctx, tx, params); err != nil {
		return fmt.Errorf("eventbus: enqueue deliveries: %w", err)
	}
	return nil
}

// redeliver enqueues an extra delivery job (used by tests to simulate duplicates).
func (b *Bus) redeliver(ctx context.Context, tx pgx.Tx, id uuid.UUID, handler string) error {
	_, err := b.insert.InsertTx(ctx, tx, DeliverArgs{EventID: id, Handler: handler}, nil)
	return err
}
