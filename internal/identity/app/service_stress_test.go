//go:build stress

package app_test

// Load tests: heavy and machine-dependent, so outside the default `go test` (run with
// `make stress`). The deterministic guarantees are covered by the ordinary tests.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akarso/vod/internal/identity/adapters/postgres"
	"github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

// Needs at least 2 cores (GOMAXPROCS >= 2). With one, the attackers' 3 million wake-ups a
// second starve the scheduler: the few attacker transactions the per-IP budget admits hold
// the gate far past GateWait and the admin gets 503. That is a CPU-capacity limit, which
// nginx's limit_req is there to keep away; no in-process budget can fix it.
func TestAFloodAtTheAdminEndpointCannotStarveTheAdmin(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("needs >= 2 cores: see the comment above")
	}
	ctx := context.Background()
	pool := testdb.New(t)
	m := &fakeMailer{}
	s := app.NewService(postgres.NewRepo(pool), m, app.Options{BaseURL: "https://x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}) // real limits
	_, _, _ = s.CreateAdmin(ctx, "boss@x.pl", domain.RoleAdmin)
	// 3000 attackers on one IP (one client, many connections), each sending every 1 ms for
	// 1.5 s. Without the per-IP budget this load slows the gate enough that the admin times
	// out (the test fails). Paced, not a tight loop: refused requests return at once, and
	// spinning would only starve the CPU of the test machine.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var sent atomic.Int64
	for g := 0; g < 3000; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				_ = s.RequestLink(ctx, fmt.Sprintf("nobody%d-%d@x.pl", g, i), domain.ScopeAdmin, "6.6.6.6", app.Locale{})
				sent.Add(1)
				time.Sleep(time.Millisecond)
			}
		}()
	}
	time.Sleep(500 * time.Millisecond) // the flood is under way
	bossErr := s.RequestLink(ctx, "boss@x.pl", domain.ScopeAdmin, "1.1.1.1", app.Locale{})
	time.Sleep(time.Second)
	close(stop)
	wg.Wait()
	s.Wait()
	if bossErr != nil {
		t.Fatalf("the admin was refused during a flood of %d requests: %v", sent.Load(), bossErr)
	}
	if mails := m.all(); len(mails) != 1 || mails[0].to != "boss@x.pl" {
		t.Fatalf("mails = %+v, want one to the admin", mails)
	}
}
