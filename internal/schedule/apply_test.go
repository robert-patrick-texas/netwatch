package schedule

import (
	"context"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
)

// TestApplyCountsAnObservationOnce checks that a stored observation adds to its
// 1m bucket once, so a replay of the same observation leaves the bucket alone.
func TestApplyCountsAnObservationOnce(t *testing.T) {
	s, _, st := newTestScheduler(t, 1)
	m := addMonitor(t, st, "m1", nil)
	ctx := context.Background()
	obs := domain.Observation{
		ID: "o1", MonitorID: m.ID,
		ScheduledAt: t0, StartedAt: t0, FinishedAt: t0.Add(30 * time.Second),
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1, RTTsNs: []int64{2_000_000},
	}
	for i := 0; i < 2; i++ {
		if err := s.apply(ctx, m, obs); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	start, end := rollup.Align1m(obs.FinishedAt)
	bs, err := st.ListBuckets(ctx, m.ID, domain.Bucket1m, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 {
		t.Fatalf("buckets = %d, want 1", len(bs))
	}
	if bs[0].SampleCount != 1 || bs[0].Sent != 1 || bs[0].OK != 1 {
		t.Fatalf("bucket = samples %d, sent %d, ok %d; want 1, 1, 1", bs[0].SampleCount, bs[0].Sent, bs[0].OK)
	}
	got, err := st.ListObservations(ctx, m.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("observations = %d, want 1", len(got))
	}
}
