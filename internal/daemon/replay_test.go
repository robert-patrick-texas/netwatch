package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
	"netwatch/internal/store"
)

// TestApplyReplayedAddsTheBucketOnce checks that a replayed observation reaches
// its 1m bucket, and that a second replay of it changes nothing.
func TestApplyReplayedAddsTheBucketOnce(t *testing.T) {
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.UpsertMonitor(ctx, domain.Monitor{ID: "m1"}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 20, 10, 0, 30, 0, time.UTC)
	obs := domain.Observation{ID: "o1", MonitorID: "m1", ScheduledAt: at, StartedAt: at, FinishedAt: at,
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1, RTTsNs: []int64{3_000_000}}
	for i := 0; i < 2; i++ {
		if err := applyReplayed(ctx, st, obs); err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
	}
	start, end := rollup.Align1m(at)
	bs, err := st.ListBuckets(ctx, "m1", domain.Bucket1m, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 || bs[0].SampleCount != 1 || bs[0].OK != 1 {
		t.Fatalf("buckets after two replays = %+v; want one bucket with one sample", bs)
	}
}
