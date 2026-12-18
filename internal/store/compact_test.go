package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
	"netwatch/internal/store"
)

func TestCompact15mIdempotent(t *testing.T) {
	dir := t.TempDir()
	s, err := store.OpenSQLite(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 7, 0, 0, time.UTC)
	start15, end15 := rollup.Align15m(now)
	// Three 1m buckets inside the 15m window.
	for i := 0; i < 3; i++ {
		st := start15.Add(time.Duration(i) * time.Minute)
		b := domain.LatencyBucket{
			MonitorID: "m1", Kind: domain.Bucket1m, Start: st, End: st.Add(time.Minute),
			Sent: 5, OK: 5, SampleCount: 1, SumRTTNs: 5e6, MinRTTNs: 1e6, MaxRTTNs: 1e6,
		}
		if err := s.MergeRollup(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Compact15m(ctx, "m1", now); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact15m(ctx, "m1", now); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListBuckets(ctx, "m1", domain.Bucket15m, start15, end15.Add(time.Minute))
	if err != nil || len(got) != 1 {
		t.Fatalf("got=%v err=%v", got, err)
	}
	if got[0].Sent != 15 {
		t.Fatalf("Sent=%d want 15 (double-compact must not double-count)", got[0].Sent)
	}
	if got[0].SampleCount != 3 {
		t.Fatalf("SampleCount=%d want 3", got[0].SampleCount)
	}
}
