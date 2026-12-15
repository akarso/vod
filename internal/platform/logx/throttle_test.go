package logx

import (
	"testing"
	"time"
)

func TestThrottle(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	th := &Throttle{Every: 10 * time.Second, Clock: func() time.Time { return now }}
	if ok, _ := th.Allow("a"); !ok {
		t.Fatal("first line must pass")
	}
	for i := 0; i < 3; i++ {
		if ok, _ := th.Allow("a"); ok {
			t.Fatal("within Every the same key is held back")
		}
	}
	if ok, _ := th.Allow("b"); !ok {
		t.Fatal("another key has its own window")
	}
	now = now.Add(10 * time.Second)
	if ok, skipped := th.Allow("a"); !ok || skipped != 3 {
		t.Fatalf("after Every: ok=%v skipped=%d, want true 3", ok, skipped)
	}
}
