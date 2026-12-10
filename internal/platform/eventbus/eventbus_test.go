package eventbus

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

func newBus(t *testing.T) (*Bus, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	bus, err := New(pool, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return bus, pool
}

func start(t *testing.T, bus *Bus) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bus.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("bus.Run did not stop")
		}
	})
}

func count(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func evt() Event { return Event{Type: "test.happened", Payload: json.RawMessage(`{"a":1}`)} }

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestPublish_RollbackDropsEventAndJobs(t *testing.T) {
	bus, pool := newBus(t)
	bus.Subscribe("h", "test.happened", func(context.Context, pgx.Tx, Event) error { return nil })
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(ctx, tx, evt()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "domain_events"); n != 0 {
		t.Errorf("domain_events = %d, want 0", n)
	}
	if n := count(t, pool, "river_job"); n != 0 {
		t.Errorf("river_job = %d, want 0", n)
	}
}

func TestPublish_CommitDeliversToSubscriber(t *testing.T) {
	bus, pool := newBus(t)
	var calls atomic.Int32
	var got Event
	bus.Subscribe("h", "test.happened", func(_ context.Context, _ pgx.Tx, e Event) error {
		got = e
		calls.Add(1)
		return nil
	})
	start(t, bus)
	ctx := context.Background()
	e := evt()
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error { return bus.Publish(ctx, tx, e) }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return calls.Load() == 1 })
	if got.Type != "test.happened" || string(got.Payload) == "" || got.ID == uuid.Nil {
		t.Fatalf("unexpected event delivered: %+v", got)
	}
	if n := count(t, pool, "domain_events"); n != 1 {
		t.Errorf("domain_events = %d, want 1", n)
	}
}

func TestHandler_DuplicateDeliveryRunsOnce(t *testing.T) {
	bus, pool := newBus(t)
	var calls atomic.Int32
	bus.Subscribe("h", "test.happened", func(context.Context, pgx.Tx, Event) error { calls.Add(1); return nil })
	ctx := context.Background()
	e := evt()
	e.ID = uuid.New()
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if err := bus.Publish(ctx, tx, e); err != nil {
			return err
		}
		return bus.redeliver(ctx, tx, e.ID, "h") // second job for the same (event, handler)
	}); err != nil {
		t.Fatal(err)
	}
	start(t, bus)
	waitFor(t, func() bool { return count(t, pool, "processed_events") == 1 })
	waitFor(t, func() bool { return count(t, pool, "river_job WHERE state='completed'") == 2 })
	if n := calls.Load(); n != 1 {
		t.Fatalf("handler ran %d times, want 1", n)
	}
}

func TestHandler_ErrorRollsBackMarkAndRetries(t *testing.T) {
	bus, pool := newBus(t)
	var calls atomic.Int32
	bus.Subscribe("h", "test.happened", func(context.Context, pgx.Tx, Event) error {
		if calls.Add(1) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	})
	start(t, bus)
	ctx := context.Background()
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error { return bus.Publish(ctx, tx, evt()) }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return calls.Load() >= 1 })
	if n := count(t, pool, "processed_events"); n != 0 {
		t.Fatalf("processed_events = %d after failed handler, want 0", n)
	}
}

func TestTwoSubscribers_EachGetsEvent(t *testing.T) {
	bus, pool := newBus(t)
	var a, b atomic.Int32
	bus.Subscribe("a", "test.happened", func(context.Context, pgx.Tx, Event) error { a.Add(1); return nil })
	bus.Subscribe("b", "test.happened", func(context.Context, pgx.Tx, Event) error { b.Add(1); return nil })
	bus.Subscribe("other", "other.type", func(context.Context, pgx.Tx, Event) error { t.Error("wrong type"); return nil })
	start(t, bus)
	ctx := context.Background()
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error { return bus.Publish(ctx, tx, evt()) }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return a.Load() == 1 && b.Load() == 1 })
}

func TestPublish_NoSubscribersStillStoresEvent(t *testing.T) {
	bus, pool := newBus(t)
	ctx := context.Background()
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error { return bus.Publish(ctx, tx, evt()) }); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "domain_events"); n != 1 {
		t.Fatalf("domain_events = %d, want 1", n)
	}
}

func TestSubscribe_DuplicateNamePanics(t *testing.T) {
	bus, _ := newBus(t)
	h := func(context.Context, pgx.Tx, Event) error { return nil }
	bus.Subscribe("same", "a", h)
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate subscriber name must panic")
		}
	}()
	bus.Subscribe("same", "b", h)
}

func TestRun_GracefulShutdownLetsRunningJobFinish(t *testing.T) {
	bus, pool := newBus(t)
	started := make(chan struct{})
	var once sync.Once
	bus.Subscribe("slow", "test.happened", func(context.Context, pgx.Tx, Event) error {
		once.Do(func() { close(started) })
		time.Sleep(700 * time.Millisecond)
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bus.Run(ctx) }()
	if err := db.WithTx(context.Background(), pool, func(tx pgx.Tx) error { return bus.Publish(ctx, tx, evt()) }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(15 * time.Second):
		t.Fatal("handler never started")
	}
	cancel() // SIGTERM equivalent while the job is running
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return")
	}
	if n := count(t, pool, "processed_events"); n != 1 {
		t.Fatalf("processed_events = %d, want 1 (running job must finish on shutdown)", n)
	}
	if n := count(t, pool, "river_job WHERE state = 'completed'"); n != 1 {
		t.Fatalf("completed jobs = %d, want 1", n)
	}
}

func TestSubscribe_EmptyNamePanics(t *testing.T) {
	bus, _ := newBus(t)
	defer func() {
		if recover() == nil {
			t.Fatal("empty subscriber name must panic")
		}
	}()
	bus.Subscribe("", "a", func(context.Context, pgx.Tx, Event) error { return nil })
}

func TestRun_DrainTimeoutReturnsErrorAndDoesNotHang(t *testing.T) {
	bus, pool := newBus(t)
	bus.SetShutdownTimeout(300 * time.Millisecond)
	started := make(chan struct{})
	var once sync.Once
	bus.Subscribe("stuck", "test.happened", func(context.Context, pgx.Tx, Event) error {
		once.Do(func() { close(started) })
		time.Sleep(3 * time.Second) // ignores its context
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bus.Run(ctx) }()
	if err := db.WithTx(context.Background(), pool, func(tx pgx.Tx) error { return bus.Publish(ctx, tx, evt()) }); err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "drain") {
			t.Fatalf("err = %v, want drain-timeout error", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run hung after drain timeout")
	}
}

func TestRun_AlreadyCancelledContextReturnsCleanly(t *testing.T) {
	bus, _ := newBus(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- bus.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run hung")
	}
}
