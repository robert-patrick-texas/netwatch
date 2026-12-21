package clock

import (
	"sync"
	"testing"
	"time"
)

func TestFakeAdvanceAndSet(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))
	f := NewFake(start)
	if got := f.Now(); !got.Equal(start) || got.Location() != time.UTC {
		t.Fatalf("Now = %v, want %v in UTC", got, start)
	}
	f.Advance(90 * time.Second)
	if got := f.Since(start); got != 90*time.Second {
		t.Fatalf("Since = %v", got)
	}
	if got := f.Monotonic(); got != 90*time.Second {
		t.Fatalf("Monotonic = %v", got)
	}
	back := start.Add(-time.Hour)
	f.Set(back)
	if !f.Now().Equal(back) {
		t.Fatalf("Set: Now = %v", f.Now())
	}
	if got := f.Monotonic(); got != 90*time.Second {
		t.Fatalf("Set must not move the monotonic clock: %v", got)
	}
}

func TestFakeConcurrentUse(t *testing.T) {
	f := NewFake(time.Unix(0, 0))
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); f.Advance(time.Second) }()
		go func() { defer wg.Done(); _ = f.Now(); _ = f.Monotonic() }()
	}
	wg.Wait()
	if got := f.Monotonic(); got != 4*time.Second {
		t.Fatalf("Monotonic = %v", got)
	}
}

func TestRealClock(t *testing.T) {
	r := NewReal()
	now := r.Now()
	if now.Location() != time.UTC {
		t.Fatalf("Now not UTC: %v", now.Location())
	}
	if d := r.Since(now.Add(-time.Second)); d < time.Second {
		t.Fatalf("Since = %v", d)
	}
	if r.Monotonic() < 0 {
		t.Fatal("Monotonic went negative")
	}
}
