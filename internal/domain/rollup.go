package domain

import (
	"encoding/json"
	"math"
	"time"
)

// BucketKind selects rollup resolution.
type BucketKind string

const (
	Bucket1m  BucketKind = "1m"
	Bucket15m BucketKind = "15m"
)

// Retention defaults.
const (
	// RawRetention is a day more than a week, so that a 7-day availability
	// report still finds the checks just before its window.
	RawRetention     = 8 * 24 * time.Hour
	Bucket1mRetain   = 30 * 24 * time.Hour
	Bucket15mRetain  = 400 * 24 * time.Hour
	DefaultStaleMult = 2 // stale_after = interval * this
)

// LatencyBucket is a mergeable rollup for one monitor and time window.
type LatencyBucket struct {
	MonitorID MonitorID  `json:"monitor_id"`
	Kind      BucketKind `json:"kind"`
	Start     time.Time  `json:"start"` // UTC-aligned inclusive
	End       time.Time  `json:"end"`   // exclusive

	Sent     int64 `json:"sent"`
	OK       int64 `json:"ok"`
	Lost     int64 `json:"lost"` // timeouts + fails (no RTT)
	SumRTTNs int64 `json:"sum_rtt_ns"`
	MinRTTNs int64 `json:"min_rtt_ns"` // 0 if OK==0
	MaxRTTNs int64 `json:"max_rtt_ns"`

	// Hist is a log2 latency histogram in nanoseconds (mergeable).
	// Buckets[i] counts samples with rtt in [2^i, 2^(i+1)) ns; index 0 is [0,1).
	Hist []uint64 `json:"hist,omitempty"`

	SampleCount int64 `json:"sample_count"` // observations merged into this bucket
}

// AvailabilityReport is a time-weighted availability result.
type AvailabilityReport struct {
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`

	UpNs         int64   `json:"up_ns"`
	DownNs       int64   `json:"down_ns"`
	UnknownNs    int64   `json:"unknown_ns"`
	ExcludedNs   int64   `json:"excluded_ns"`
	Coverage     float64 `json:"observed_coverage"` // (up+down+excluded) / window; unknown reduces coverage
	Availability float64 `json:"availability"`      // up/(up+down); NaN if no eligible (JSON null)
	SLATier      string  `json:"sla_tier"`          // never rounded up
}

// MarshalJSON encodes NaN availability as JSON null (valid for empty eligible windows).
func (r AvailabilityReport) MarshalJSON() ([]byte, error) {
	type alias struct {
		WindowStart  time.Time `json:"window_start"`
		WindowEnd    time.Time `json:"window_end"`
		UpNs         int64     `json:"up_ns"`
		DownNs       int64     `json:"down_ns"`
		UnknownNs    int64     `json:"unknown_ns"`
		ExcludedNs   int64     `json:"excluded_ns"`
		Coverage     float64   `json:"observed_coverage"`
		Availability *float64  `json:"availability"`
		SLATier      string    `json:"sla_tier"`
	}
	a := alias{
		WindowStart: r.WindowStart, WindowEnd: r.WindowEnd,
		UpNs: r.UpNs, DownNs: r.DownNs, UnknownNs: r.UnknownNs, ExcludedNs: r.ExcludedNs,
		Coverage: r.Coverage, SLATier: r.SLATier,
	}
	if !math.IsNaN(r.Availability) && !math.IsInf(r.Availability, 0) {
		v := r.Availability
		a.Availability = &v
	}
	return json.Marshal(a)
}

// SLATiers are comparison thresholds; never round up into a better tier.
var SLATiers = []struct {
	Name string
	Min  float64
}{
	{"100%", 1.0},
	{"99.999%", 0.99999},
	{"99.99%", 0.9999},
	{"99.9%", 0.999},
	{"99.5%", 0.995},
	{"<99.5%", 0},
}
