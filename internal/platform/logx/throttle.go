package logx

import (
	"sync"
	"time"
)

// Throttle lets at most one log line per key through every Every, so a flood of the same
// event does not become a flood of log lines. The zero value is not usable: set Every.
type Throttle struct {
	Every time.Duration
	Clock func() time.Time // nil: time.Now

	mu      sync.Mutex
	last    map[string]time.Time
	skipped map[string]int
}

// Allow reports whether a line for key may be written now and, if so, how many lines for
// key were held back since the last one.
func (t *Throttle) Allow(key string) (ok bool, skipped int) {
	now := time.Now()
	if t.Clock != nil {
		now = t.Clock()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last, t.skipped = map[string]time.Time{}, map[string]int{}
	}
	if last, seen := t.last[key]; seen && now.Sub(last) < t.Every {
		t.skipped[key]++
		return false, 0
	}
	skipped = t.skipped[key]
	t.last[key], t.skipped[key] = now, 0
	return true, skipped
}
