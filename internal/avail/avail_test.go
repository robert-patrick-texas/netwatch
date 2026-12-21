package avail

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestTierNeverRoundsUp(t *testing.T) {
	// Just under 99.99% must not become 99.99%
	r := 0.99989
	if Tier(r) == "99.99%" {
		t.Fatalf("rounded up: %s", Tier(r))
	}
	if Tier(1.0) != "100%" {
		t.Fatalf("got %s", Tier(1.0))
	}
	if Tier(0.9999) != "99.99%" {
		t.Fatalf("got %s", Tier(0.9999))
	}
}

func TestWorkedTimeline(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := base.Add(10 * time.Minute)
	// Explicit segments matching MEASUREMENT.md worked example (simplified).
	segs := []Segment{
		{Start: base, End: base.Add(4 * time.Minute), State: domain.StateHealthy},
		{Start: base.Add(4 * time.Minute), End: base.Add(6 * time.Minute), State: domain.StateDown},
		{Start: base.Add(6 * time.Minute), End: base.Add(6 * time.Minute), State: domain.StateHealthy},                                // zero
		{Start: base.Add(6 * time.Minute), End: base.Add(8 * time.Minute), State: domain.StateHealthy, Excluded: true},                // maint
		{Start: base.Add(8 * time.Minute), End: base.Add(9*time.Minute + 30*time.Second), State: domain.StateUnknown, Excluded: true}, // paused
		{Start: base.Add(9*time.Minute + 30*time.Second), End: end, State: domain.StateHealthy},
	}
	rep := Compute(base, end, segs)
	if rep.DownNs != int64(2*time.Minute) {
		t.Fatalf("down=%d want 2m", rep.DownNs)
	}
	if rep.ExcludedNs < int64(3*time.Minute) {
		t.Fatalf("excluded=%d", rep.ExcludedNs)
	}
	// up: 0-4 + 9:30-10 = 4m + 30s
	wantUp := int64(4*time.Minute + 30*time.Second)
	if rep.UpNs != wantUp {
		t.Fatalf("up=%d want %d", rep.UpNs, wantUp)
	}
	if math.IsNaN(rep.Availability) {
		t.Fatal("availability NaN")
	}
	elig := float64(rep.UpNs) / float64(rep.UpNs+rep.DownNs)
	if math.Abs(rep.Availability-elig) > 1e-12 {
		t.Fatalf("avail=%v", rep.Availability)
	}
}

func TestEmptyEligible(t *testing.T) {
	base := time.Now().UTC()
	rep := Compute(base, base.Add(time.Hour), []Segment{
		{Start: base, End: base.Add(time.Hour), State: domain.StateUnknown},
	})
	if !math.IsNaN(rep.Availability) {
		t.Fatalf("want NaN got %v", rep.Availability)
	}
	if rep.Coverage != 0 {
		t.Fatalf("unknown-only window coverage want 0 got %v", rep.Coverage)
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"availability":null`) {
		t.Fatalf("JSON should null availability: %s", b)
	}
}
