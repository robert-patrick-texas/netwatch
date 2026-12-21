package rollup

import (
	"math"
	"reflect"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestAlignIsUTCAndHalfOpen(t *testing.T) {
	zone := time.FixedZone("UTC+5:30", 5*3600+1800)
	cases := []struct {
		in              time.Time
		start1, start15 time.Time
	}{
		{time.Date(2026, 6, 1, 12, 14, 59, 999999999, time.UTC), time.Date(2026, 6, 1, 12, 14, 0, 0, time.UTC), time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)},
		{time.Date(2026, 6, 1, 12, 15, 0, 0, time.UTC), time.Date(2026, 6, 1, 12, 15, 0, 0, time.UTC), time.Date(2026, 6, 1, 12, 15, 0, 0, time.UTC)},
		// 17:59 at UTC+5:30 is 12:29 UTC: the 15m window is UTC, not local.
		{time.Date(2026, 6, 1, 17, 59, 30, 0, zone), time.Date(2026, 6, 1, 12, 29, 0, 0, time.UTC), time.Date(2026, 6, 1, 12, 15, 0, 0, time.UTC)},
		{time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC), time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), time.Date(2026, 12, 31, 23, 45, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		s1, e1 := Align1m(c.in)
		if !s1.Equal(c.start1) || s1.Location() != time.UTC || e1.Sub(s1) != time.Minute {
			t.Errorf("Align1m(%s) = %s, %s", c.in, s1, e1)
		}
		s15, e15 := Align15m(c.in)
		if !s15.Equal(c.start15) || s15.Location() != time.UTC || e15.Sub(s15) != 15*time.Minute {
			t.Errorf("Align15m(%s) = %s, %s", c.in, s15, e15)
		}
	}
}

func TestHistAddIndex(t *testing.T) {
	for _, c := range []struct {
		rtt int64
		idx int
	}{{-5, 0}, {0, 0}, {1, 0}, {2, 1}, {3, 1}, {4, 2}, {int64(time.Millisecond), 19}, {math.MaxInt64, 62}} {
		h := HistAdd(nil, c.rtt)
		if len(h) != histSize || h[c.idx] != 1 {
			t.Errorf("HistAdd(%d): len %d, want count 1 at index %d: %v", c.rtt, len(h), c.idx, h)
		}
	}
	short := []uint64{7}
	h := HistAdd(short, 2)
	if len(h) != histSize || h[0] != 7 || h[1] != 1 {
		t.Errorf("HistAdd on a short hist = %v", h[:3])
	}
}

func TestHistMerge(t *testing.T) {
	b := make([]uint64, histSize+3)
	b[1], b[histSize+1] = 2, 9 // counts past the end are ignored
	got := HistMerge(nil, b)
	if len(got) != histSize || got[1] != 2 {
		t.Errorf("HistMerge(nil, b) = %v", got[:3])
	}
	got = HistMerge(got, []uint64{1, 1})
	if got[0] != 1 || got[1] != 3 {
		t.Errorf("HistMerge adds = %v", got[:3])
	}
}

func TestPercentileEdges(t *testing.T) {
	var h []uint64
	h = HistAdd(h, 3) // bucket [2,4): midpoint 3
	h = HistAdd(h, 1000)
	if got := Percentile(h, 0); got != 0 {
		t.Errorf("p0 = %d", got)
	}
	if got := Percentile(h, -1); got != 0 {
		t.Errorf("p<0 = %d", got)
	}
	if got := Percentile(h, 0.5); got != 3 {
		t.Errorf("p50 = %d, want 3", got)
	}
	if got, max := Percentile(h, 2), Percentile(h, 1); got != max || max != 768 {
		t.Errorf("p>1 = %d, p100 = %d, want both 768 (midpoint of [512,1024))", got, max)
	}
	if got := Percentile(h, math.NaN()); got != 0 {
		t.Errorf("pNaN = %d, want 0", got)
	}
	if got := Percentile(HistAdd(nil, 0), 0.5); got != 1 {
		t.Errorf("p50 of a zero RTT = %d, want 1 (midpoint of [0,2))", got)
	}
}

func TestMergeBucketsExtrema(t *testing.T) {
	var dst domain.LatencyBucket
	dst = MergeBuckets(dst, domain.LatencyBucket{Sent: 3, Lost: 3}) // all lost: no RTT
	if dst.MinRTTNs != 0 || dst.MaxRTTNs != 0 || dst.Sent != 3 || dst.Lost != 3 {
		t.Fatalf("all-lost merge = %+v", dst)
	}
	dst = MergeBuckets(dst, domain.LatencyBucket{Sent: 1, OK: 1, MinRTTNs: 5, MaxRTTNs: 5, SumRTTNs: 5, SampleCount: 1})
	dst = MergeBuckets(dst, domain.LatencyBucket{Sent: 1, OK: 1, MinRTTNs: 2, MaxRTTNs: 9, SumRTTNs: 11, SampleCount: 1})
	dst = MergeBuckets(dst, domain.LatencyBucket{Sent: 1, OK: 1, SampleCount: 1}) // OK without RTT keeps min
	want := domain.LatencyBucket{Sent: 6, OK: 3, Lost: 3, SumRTTNs: 16, MinRTTNs: 2, MaxRTTNs: 9, SampleCount: 3}
	dst.Hist = nil
	if !reflect.DeepEqual(dst, want) {
		t.Errorf("merged = %+v, want %+v", dst, want)
	}
}

func TestFromObservationCounts(t *testing.T) {
	s, e := Align1m(time.Date(2026, 6, 1, 12, 0, 30, 0, time.UTC))
	// An HTTP check: OK with no RTT list.
	b := FromObservation("m1", s, e, domain.Observation{Sent: 1, OK: 1})
	if b.OK != 1 || b.Lost != 0 || b.SampleCount != 1 || b.Kind != domain.Bucket1m || !b.Start.Equal(s) || !b.End.Equal(e) {
		t.Errorf("no-RTT bucket = %+v", b)
	}
	// OK above Sent would give a negative loss: Timeouts is used instead.
	b = FromObservation("m1", s, e, domain.Observation{Sent: 1, OK: 2, Timeouts: 0})
	if b.Lost != 0 {
		t.Errorf("Lost = %d, want 0", b.Lost)
	}
	b = FromObservation("m1", s, e, domain.Observation{Sent: 4, OK: 2, RTTsNs: []int64{1e6, 3e6}})
	if b.OK != 2 || b.Lost != 2 || b.SumRTTNs != 4e6 || b.MinRTTNs != 1e6 || b.MaxRTTNs != 3e6 {
		t.Errorf("RTT bucket = %+v", b)
	}
	if Mean(b) != 2e6 || Loss(b) != 0.5 {
		t.Errorf("mean %v loss %v", Mean(b), Loss(b))
	}
}

func TestMeanAndLossNeverNaN(t *testing.T) {
	var empty domain.LatencyBucket
	if m, l := Mean(empty), Loss(empty); m != 0 || l != 0 || math.IsNaN(m) || math.IsNaN(l) {
		t.Errorf("empty bucket: mean %v, loss %v", m, l)
	}
}
