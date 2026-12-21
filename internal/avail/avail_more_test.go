package avail

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
)

// TestDocWorkedTimeline runs the worked example in docs/MEASUREMENT.md through
// the threshold state machine, the timeline builder and Compute.
func TestDocWorkedTimeline(t *testing.T) {
	at := func(m, s int) time.Time { return time.Date(2026, 1, 1, 10, m, s, 0, time.UTC) }
	ob := func(tm time.Time, o domain.Outcome) domain.Observation {
		return domain.Observation{MonitorID: "m1", FinishedAt: tm, Outcome: o}
	}
	ok, fail := domain.OutcomeOK, domain.OutcomeFail
	obs := []domain.Observation{
		ob(at(0, 0), ok), ob(at(1, 0), ok),
		ob(at(2, 0), fail), ob(at(3, 0), fail), ob(at(4, 0), fail), // down from 10:04
		ob(at(5, 0), ok), ob(at(6, 0), ok), // healthy again at 10:06
		ob(at(7, 0), ok),  // measured during maintenance
		ob(at(9, 30), ok), // resume
	}
	maint := []TimeRange{{Start: at(6, 0), End: at(8, 0)}}
	paused := []TimeRange{{Start: at(8, 0), End: at(9, 30)}}
	rep := FromObservations(at(0, 0), at(10, 0), obs, 3, 2, 2*time.Minute, maint, paused)

	want := domain.AvailabilityReport{
		UpNs:       int64(4*time.Minute + 30*time.Second), // 10:00–10:04 and 10:09:30–10:10
		DownNs:     int64(2 * time.Minute),                // 10:04–10:06
		ExcludedNs: int64(3*time.Minute + 30*time.Second), // maintenance 10:06–10:08, paused 10:08–10:09:30
		UnknownNs:  0,
	}
	if rep.UpNs != want.UpNs || rep.DownNs != want.DownNs || rep.ExcludedNs != want.ExcludedNs || rep.UnknownNs != 0 {
		t.Fatalf("up=%v down=%v excluded=%v unknown=%v", time.Duration(rep.UpNs), time.Duration(rep.DownNs),
			time.Duration(rep.ExcludedNs), time.Duration(rep.UnknownNs))
	}
	if math.Abs(rep.Availability-4.5/6.5) > 1e-12 {
		t.Fatalf("availability=%v want %v", rep.Availability, 4.5/6.5)
	}
	if rep.Coverage != 1 || rep.SLATier != "<99.5%" {
		t.Fatalf("coverage=%v tier=%s", rep.Coverage, rep.SLATier)
	}
}

func TestBuildSegmentsUnknownGaps(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := base.Add(10 * time.Minute)

	// No observations: the whole window is unknown.
	rep := FromObservations(base, end, nil, 3, 2, time.Minute, nil, nil)
	if rep.UnknownNs != int64(10*time.Minute) || !math.IsNaN(rep.Availability) || rep.SLATier != "n/a" {
		t.Fatalf("empty: %+v", rep)
	}

	// Before the first observation is unknown; a gap longer than stale_after
	// turns unknown at the stale cutoff.
	obs := []domain.Observation{
		{FinishedAt: base.Add(2 * time.Minute), Outcome: domain.OutcomeOK},
		{FinishedAt: base.Add(7 * time.Minute), Outcome: domain.OutcomeOK},
	}
	rep = FromObservations(base, end, obs, 3, 2, 2*time.Minute, nil, nil)
	// unknown: 10:00–10:02, 10:04–10:07, 10:09–10:10 = 6m; up: 10:02–10:04, 10:07–10:09 = 4m
	if rep.UnknownNs != int64(6*time.Minute) || rep.UpNs != int64(4*time.Minute) {
		t.Fatalf("unknown=%v up=%v", time.Duration(rep.UnknownNs), time.Duration(rep.UpNs))
	}
	if rep.Coverage != 0.4 || rep.Availability != 1 || rep.SLATier != "100%" {
		t.Fatalf("coverage=%v avail=%v tier=%s", rep.Coverage, rep.Availability, rep.SLATier)
	}

	// Zero stale_after uses 2 minutes.
	segs := BuildSegments(base, end, obs[:1], nil, nil, nil, 0)
	if last := segs[len(segs)-1]; last.State != domain.StateUnknown || !last.Start.Equal(base.Add(4*time.Minute)) {
		t.Fatalf("default stale cutoff: %+v", segs)
	}
}

func TestBuildSegmentsOutcomeFallback(t *testing.T) {
	// With no state trail, each observation's outcome sets the state.
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	obs := []domain.Observation{
		{FinishedAt: base, Outcome: domain.OutcomeDegraded},
		{FinishedAt: base.Add(time.Minute), Outcome: domain.OutcomeTimeout},
		{FinishedAt: base.Add(2 * time.Minute), Outcome: domain.OutcomeOK},
	}
	rep := Compute(base, base.Add(3*time.Minute), BuildSegments(base, base.Add(3*time.Minute), obs, nil, nil, nil, time.Hour))
	// Degraded counts as up.
	if rep.UpNs != int64(2*time.Minute) || rep.DownNs != int64(time.Minute) {
		t.Fatalf("up=%v down=%v", time.Duration(rep.UpNs), time.Duration(rep.DownNs))
	}
}

func TestComputeClipsAndCountsStates(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := base.Add(10 * time.Minute)
	segs := []Segment{
		{Start: base.Add(-time.Hour), End: base.Add(2 * time.Minute), State: domain.StateHealthy}, // clipped to 2m
		{Start: base.Add(2 * time.Minute), End: base.Add(3 * time.Minute), State: domain.StateStale},
		{Start: base.Add(3 * time.Minute), End: base.Add(4 * time.Minute), State: domain.StateDegraded},
		{Start: base.Add(4 * time.Minute), End: base.Add(time.Hour), State: domain.StateDown}, // clipped to 6m
		{Start: end.Add(time.Minute), End: end.Add(2 * time.Minute), State: domain.StateDown}, // outside
	}
	rep := Compute(base, end, segs)
	if rep.UpNs != int64(3*time.Minute) || rep.DownNs != int64(6*time.Minute) || rep.UnknownNs != int64(time.Minute) {
		t.Fatalf("%+v", rep)
	}
	if rep.Coverage != 0.9 {
		t.Fatalf("coverage=%v", rep.Coverage)
	}
}

func TestComputeEmptyWindowIsNotZeroPercent(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, end := range []time.Time{base, base.Add(-time.Minute)} {
		rep := Compute(base, end, []Segment{{Start: base, End: base.Add(time.Minute), State: domain.StateDown}})
		if !math.IsNaN(rep.Availability) || rep.SLATier != "n/a" {
			t.Fatalf("empty window: availability=%v tier=%q, want NaN and n/a", rep.Availability, rep.SLATier)
		}
	}
}

func TestTierBoundaries(t *testing.T) {
	cases := []struct {
		ratio float64
		want  string
	}{
		{1.0, "100%"},
		{0.9999999999, "99.999%"},
		{0.99999, "99.999%"},
		{0.999989999, "99.99%"},
		{0.9999, "99.99%"},
		{0.99989, "99.9%"},
		{0.999, "99.9%"},
		{0.995, "99.5%"},
		{0.99499999, "<99.5%"},
		{0, "<99.5%"},
		{math.NaN(), "n/a"},
	}
	for _, c := range cases {
		if got := Tier(c.ratio); got != c.want {
			t.Errorf("Tier(%v) = %s, want %s", c.ratio, got, c.want)
		}
	}
}

func TestComputeTierNeverRoundsUpByNanoseconds(t *testing.T) {
	// A 30-day window with 1ns more downtime than 99.99% allows. The float
	// ratio is within 1e-15 of 0.9999; the tier must still be 99.9%.
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := base.Add(30 * 24 * time.Hour)
	window := end.Sub(base).Nanoseconds()
	down := window/10000 + 1
	mid := end.Add(-time.Duration(down))
	rep := Compute(base, end, []Segment{
		{Start: base, End: mid, State: domain.StateHealthy},
		{Start: mid, End: end, State: domain.StateDown},
	})
	if rep.SLATier != "99.9%" {
		t.Fatalf("tier=%s for up=%d down=%d", rep.SLATier, rep.UpNs, rep.DownNs)
	}
	// Exactly 99.99% meets the tier.
	mid = end.Add(-time.Duration(window / 10000))
	rep = Compute(base, end, []Segment{
		{Start: base, End: mid, State: domain.StateHealthy},
		{Start: mid, End: end, State: domain.StateDown},
	})
	if rep.SLATier != "99.99%" {
		t.Fatalf("exact 99.99%%: tier=%s", rep.SLATier)
	}
	if tierExact(0, 0) != "n/a" || tierExact(0, 5) != "<99.5%" {
		t.Fatal("tierExact edge cases")
	}
}

func TestApplyExcludeSplits(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	segs := []Segment{{Start: base, End: base.Add(10 * time.Minute), State: domain.StateDown}}
	out := applyExclude(segs, TimeRange{Start: base.Add(2 * time.Minute), End: base.Add(5 * time.Minute)})
	if len(out) != 3 || out[0].Excluded || !out[1].Excluded || out[2].Excluded {
		t.Fatalf("%+v", out)
	}
	rep := Compute(base, base.Add(10*time.Minute), out)
	if rep.DownNs != int64(7*time.Minute) || rep.ExcludedNs != int64(3*time.Minute) {
		t.Fatalf("%+v", rep)
	}
	// A range that misses the segment leaves it alone.
	out = applyExclude(segs, TimeRange{Start: base.Add(time.Hour), End: base.Add(2 * time.Hour)})
	if len(out) != 1 || out[0].Excluded {
		t.Fatalf("%+v", out)
	}
}

func TestReportJSON(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	rep := Compute(base, base.Add(time.Minute), []Segment{{Start: base, End: base.Add(time.Minute), State: domain.StateHealthy}})
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"availability":1`, `"sla_tier":"100%"`, `"observed_coverage":1`, `"up_ns":60000000000`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("%s missing %s", b, want)
		}
	}
	rep.Availability = math.Inf(1)
	b, _ = json.Marshal(rep)
	if !strings.Contains(string(b), `"availability":null`) {
		t.Fatalf("Inf must encode as null: %s", b)
	}
}
