package app

import (
	"sync"
	"time"
)

// ipLimiter is an in-memory token bucket per key (scope + client IP). It turns a flood from
// one address away before it can queue at the limit-check gate, where it would delay
// everyone else. Memory is bounded: when the current generation holds maxKeys buckets it
// becomes the old one (looked up, then dropped at the next turn), so at most 2*maxKeys are
// kept. Rotating addresses only evicts buckets, which then start full again.
type ipLimiter struct {
	mu       sync.Mutex
	rate     float64 // tokens per second
	burst    float64
	maxKeys  int
	cur, old map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newIPLimiter(rate float64, burst, maxKeys int) *ipLimiter {
	return &ipLimiter{rate: rate, burst: float64(burst), maxKeys: maxKeys, cur: map[string]*bucket{}, old: map[string]*bucket{}}
}

// allow takes a token for key at now; false when the bucket is empty.
func (l *ipLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.cur[key]
	if b == nil {
		if b = l.old[key]; b != nil {
			delete(l.old, key)
		} else {
			b = &bucket{tokens: l.burst, at: now}
		}
		if len(l.cur) >= l.maxKeys {
			l.old, l.cur = l.cur, make(map[string]*bucket, l.maxKeys)
		}
		l.cur[key] = b
	}
	if elapsed := now.Sub(b.at).Seconds(); elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed*l.rate)
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
