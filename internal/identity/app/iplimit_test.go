package app

import (
	"fmt"
	"testing"
	"time"
)

func TestIPLimiterBurstThenRate(t *testing.T) {
	l := newIPLimiter(1, 3, 100)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if !l.allow("a", now) {
			t.Fatalf("burst request %d refused", i)
		}
	}
	if l.allow("a", now) {
		t.Fatal("over the burst must be refused")
	}
	if !l.allow("b", now) {
		t.Fatal("another key has its own bucket")
	}
	if !l.allow("a", now.Add(time.Second)) || l.allow("a", now.Add(time.Second)) {
		t.Fatal("one token per second after the burst")
	}
}

func TestIPLimiterMemoryIsBounded(t *testing.T) {
	l := newIPLimiter(1, 1, 10)
	now := time.Now()
	for i := 0; i < 1000; i++ {
		l.allow(fmt.Sprint(i), now)
	}
	if n := len(l.cur) + len(l.old); n > 20 {
		t.Fatalf("%d buckets kept, want at most 2*maxKeys", n)
	}
	l.allow("x", now)
	for i := 0; i < 5; i++ { // x survives one generation turn with its state
		l.allow(fmt.Sprint("y", i), now)
	}
	if l.allow("x", now) {
		t.Fatal("an empty bucket must stay empty across a generation turn")
	}
}
