package app

import (
	"sync"
	"time"

	"github.com/akarso/vod/internal/identity/domain"
)

// warnEvery is how often one kind of refusal is logged; a flood must not become a log flood.
const warnEvery = 10 * time.Second

// warnThrottle remembers, per message, when it was last logged and how many were skipped.
type warnThrottle struct {
	mu      sync.Mutex
	last    map[string]time.Time
	skipped map[string]int
}

// warn logs msg at most once per warnEvery and scope, with the number not logged since.
func (s *Service) warn(scope domain.Scope, msg string, args ...any) {
	t := &s.warns
	key := string(scope) + " " + msg
	t.mu.Lock()
	now := s.o.Clock()
	if t.last == nil {
		t.last, t.skipped = map[string]time.Time{}, map[string]int{}
	}
	if now.Sub(t.last[key]) < warnEvery {
		t.skipped[key]++
		t.mu.Unlock()
		return
	}
	skipped := t.skipped[key]
	t.last[key], t.skipped[key] = now, 0
	t.mu.Unlock()
	s.o.Log.Warn(msg, append([]any{"scope", scope}, append(args, "not_logged_since_last", skipped)...)...)
}
