package rollup

import (
	"math"
	"time"

	"netwatch/internal/domain"
)

const histSize = 64 // covers up to ~584 years in ns; practical RTTs use low indices

// HistAdd increments the log2 bucket for rttNs (successful reply only).
func HistAdd(h []uint64, rttNs int64) []uint64 {
	if len(h) < histSize {
		n := make([]uint64, histSize)
		copy(n, h)
		h = n
	}
	idx := 0
	if rttNs > 0 {
		idx = bitLen64(uint64(rttNs)) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= histSize {
			idx = histSize - 1
		}
	}
	h[idx]++
	return h
}

func bitLen64(x uint64) int {
	if x == 0 {
		return 0
	}
	n := 0
	for x > 0 {
		x >>= 1
		n++
	}
	return n
}

// HistMerge adds b into a (same length).
func HistMerge(a, b []uint64) []uint64 {
	if len(a) < histSize {
		n := make([]uint64, histSize)
		copy(n, a)
		a = n
	}
	for i := 0; i < len(b) && i < histSize; i++ {
		a[i] += b[i]
	}
	return a
}

// Percentile estimates Pn from the histogram (successful samples only).
// Uses bucket midpoints; empty hist returns 0.
func Percentile(h []uint64, p float64) int64 {
	var total uint64
	for _, c := range h {
		total += c
	}
	if total == 0 || p <= 0 {
		return 0
	}
	if p >= 1 {
		p = 1
	}
	// Nearest-rank: ceil(p * N)
	target := uint64(math.Ceil(p * float64(total)))
	if target < 1 {
		target = 1
	}
	var seen uint64
	for i, c := range h {
		seen += c
		if seen >= target {
			lo := uint64(0)
			if i > 0 {
				lo = 1 << uint(i)
			}
			hi := uint64(1) << uint(i+1)
			return int64((lo + hi) / 2)
		}
	}
	return 0
}

// MergeBuckets merges src into dst (same monitor/kind window alignment assumed by caller).
func MergeBuckets(dst, src domain.LatencyBucket) domain.LatencyBucket {
	dst.Sent += src.Sent
	dst.OK += src.OK
	dst.Lost += src.Lost
	dst.SumRTTNs += src.SumRTTNs
	dst.SampleCount += src.SampleCount
	dst.Hist = HistMerge(dst.Hist, src.Hist)
	if src.OK > 0 {
		if dst.MinRTTNs == 0 || (src.MinRTTNs > 0 && src.MinRTTNs < dst.MinRTTNs) {
			dst.MinRTTNs = src.MinRTTNs
		}
		if src.MaxRTTNs > dst.MaxRTTNs {
			dst.MaxRTTNs = src.MaxRTTNs
		}
	}
	return dst
}

// ObserveRTT folds one successful RTT into a bucket.
func ObserveRTT(b *domain.LatencyBucket, rttNs int64) {
	b.OK++
	b.SumRTTNs += rttNs
	if b.MinRTTNs == 0 || rttNs < b.MinRTTNs {
		b.MinRTTNs = rttNs
	}
	if rttNs > b.MaxRTTNs {
		b.MaxRTTNs = rttNs
	}
	b.Hist = HistAdd(b.Hist, rttNs)
}

// FromObservation creates/updates a 1m bucket contribution from one observation.
func FromObservation(mon domain.MonitorID, start, end time.Time, obs domain.Observation) domain.LatencyBucket {
	b := domain.LatencyBucket{
		MonitorID:   mon,
		Kind:        domain.Bucket1m,
		Start:       start,
		End:         end,
		SampleCount: 1,
		Sent:        int64(obs.Sent),
		Lost:        int64(obs.Sent - obs.OK),
	}
	if b.Lost < 0 {
		b.Lost = int64(obs.Timeouts)
	}
	for _, rtt := range obs.RTTsNs {
		ObserveRTT(&b, rtt)
	}
	// OK count comes from RTTs; if outcome ok with empty RTT, still count sent/ok fields.
	if len(obs.RTTsNs) == 0 && obs.OK > 0 {
		b.OK = int64(obs.OK)
	}
	return b
}

// Align1m returns UTC-aligned [start,end) for the minute containing t.
func Align1m(t time.Time) (time.Time, time.Time) {
	t = t.UTC()
	start := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
	return start, start.Add(time.Minute)
}

// Align15m returns UTC-aligned 15-minute bucket containing t.
func Align15m(t time.Time) (time.Time, time.Time) {
	t = t.UTC()
	m := (t.Minute() / 15) * 15
	start := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), m, 0, 0, time.UTC)
	return start, start.Add(15 * time.Minute)
}

// Mean returns sum/count or 0.
func Mean(b domain.LatencyBucket) float64 {
	if b.OK == 0 {
		return 0
	}
	return float64(b.SumRTTNs) / float64(b.OK)
}

// Loss returns lost/sent or 0.
func Loss(b domain.LatencyBucket) float64 {
	if b.Sent == 0 {
		return 0
	}
	return float64(b.Lost) / float64(b.Sent)
}
