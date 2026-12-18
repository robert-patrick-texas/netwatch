package rollup

import (
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestPercentileAndMerge(t *testing.T) {
	var h []uint64
	// 10 samples at 1ms, 10 at 10ms
	for i := 0; i < 10; i++ {
		h = HistAdd(h, int64(time.Millisecond))
	}
	for i := 0; i < 10; i++ {
		h = HistAdd(h, int64(10*time.Millisecond))
	}
	p50 := Percentile(h, 0.50)
	p90 := Percentile(h, 0.90)
	if p50 <= 0 || p90 < p50 {
		t.Fatalf("p50=%d p90=%d", p50, p90)
	}
	// Merge identical hist → double counts, same percentiles
	h2 := HistMerge(nil, h)
	h2 = HistMerge(h2, h)
	if Percentile(h2, 0.50) != p50 {
		t.Fatalf("merged p50 changed")
	}
}

func TestTwoMinuteSpikeInLongWindow(t *testing.T) {
	// Simulate 60 minutes of 1ms RTTs with a 2-minute spike of 100ms.
	// Spike is ~3.3% of samples → visible in max/p99, not necessarily p95.
	var b domain.LatencyBucket
	b.Kind = domain.Bucket1m
	for m := 0; m < 60; m++ {
		rtt := int64(time.Millisecond)
		if m >= 10 && m < 12 {
			rtt = int64(100 * time.Millisecond)
		}
		for i := 0; i < 5; i++ { // unequal sample counts vs empty minutes elsewhere
			ObserveRTT(&b, rtt)
			b.Sent++
		}
	}
	if b.MinRTTNs != int64(time.Millisecond) {
		t.Fatalf("min=%d", b.MinRTTNs)
	}
	if b.MaxRTTNs != int64(100*time.Millisecond) {
		t.Fatalf("max=%d", b.MaxRTTNs)
	}
	p99 := Percentile(b.Hist, 0.99)
	if p99 < int64(50*time.Millisecond) {
		t.Fatalf("expected spike visible in p99, got %d", p99)
	}
	if Percentile(b.Hist, 0.50) > int64(5*time.Millisecond) {
		t.Fatalf("p50 should stay near baseline")
	}
}

func TestAllTimeoutBucket(t *testing.T) {
	obs := domain.Observation{Sent: 5, OK: 0, Timeouts: 5, Outcome: domain.OutcomeTimeout}
	start, end := Align1m(time.Date(2026, 1, 1, 12, 0, 30, 0, time.UTC))
	b := FromObservation("m1", start, end, obs)
	if b.OK != 0 || Mean(b) != 0 || Loss(b) != 1.0 {
		t.Fatalf("%+v mean=%v loss=%v", b, Mean(b), Loss(b))
	}
	if Percentile(b.Hist, 0.5) != 0 {
		t.Fatal("empty hist percentile")
	}
}
