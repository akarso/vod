package app

import (
	"sync"
	"time"
)

// warnEvery is how often one kind of refusal is logged; a flood must not become a log flood.
const warnEvery = 10 * time.Second

// warnThrottle remembers, per message, when it was last logged and how many were skipped.
type warnThrottle struct {
	mu      sync.Mutex
	last    map[string]time.Time
	skipped map[string]int
}

// warn logs msg at most once per warnEvery, with the number of occurrences not logged.
func (s *Service) warn(msg string, args ...any) {
	t := &s.warns
	t.mu.Lock()
	now := time.Now()
	if t.last == nil {
		t.last, t.skipped = map[string]time.Time{}, map[string]int{}
	}
	if now.Sub(t.last[msg]) < warnEvery {
		t.skipped[msg]++
		t.mu.Unlock()
		return
	}
	skipped := t.skipped[msg]
	t.last[msg], t.skipped[msg] = now, 0
	t.mu.Unlock()
	s.o.Log.Warn(msg, append(args, "not_logged_since_last", skipped)...)
}
