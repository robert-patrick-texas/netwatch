package api

import (
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
)

func TestCollectorStaleRespectsInterval(t *testing.T) {
	now := time.Now().UTC()
	fresh1m := []app.StatusRow{{
		Interval: time.Minute,
		LastAt:   now.Add(-20 * time.Second),
	}}
	if collectorStale(fresh1m, now) {
		t.Fatal("20s-old observation with 1m interval must not be stale")
	}

	stale1m := []app.StatusRow{{
		Interval: time.Minute,
		LastAt:   now.Add(-3 * time.Minute),
	}}
	if !collectorStale(stale1m, now) {
		t.Fatal("3m-old observation with 1m interval (2× stale) must be stale")
	}

	neverObserved := []app.StatusRow{{
		Interval: 10 * time.Second,
	}}
	if collectorStale(neverObserved, now) {
		t.Fatal("never-observed monitors must not count as a stall")
	}

	pausedStale := []app.StatusRow{{
		Paused:   true,
		Interval: 10 * time.Second,
		LastAt:   now.Add(-time.Hour),
	}}
	if collectorStale(pausedStale, now) {
		t.Fatal("paused monitors must be ignored")
	}

	mixed := []app.StatusRow{
		{Interval: 10 * time.Second, LastAt: now.Add(-time.Hour)},
		{Interval: time.Minute, LastAt: now.Add(-15 * time.Second)},
	}
	if collectorStale(mixed, now) {
		t.Fatal("one fresh monitor means the fleet is not stalled")
	}

	_ = domain.DefaultStaleMult
}
