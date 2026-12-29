package avail

import (
	"math"
	"math/bits"
	"time"

	"netwatch/internal/domain"
)

// Segment is a time with one check state, as [Start, End).
type Segment struct {
	Start    time.Time
	End      time.Time
	State    domain.CheckState
	Excluded bool // maintenance or paused
}

// FromObservations reports on the window [start, end).
//
// obs are in time order. They begin before the window, so that the state and
// the counters at its start are right. excl are in the order of their start.
// Time after now is unknown, whatever the last check said and whatever is planned.
func FromObservations(start, end, now time.Time, obs []domain.Observation, failTh, recoverTh int, staleAfter time.Duration, excl []domain.Exclusion) domain.AvailabilityReport {
	segs := BuildSegments(start, earliest(end, now), obs, failTh, recoverTh, staleAfter)
	return Compute(start, end, exclude(segs, excl))
}

// Compute adds up segs, which do not overlap, over [start, end). Degraded
// counts as up. Time that no segment covers is unknown. Unknown and excluded
// time stay out of the availability.
func Compute(start, end time.Time, segs []Segment) domain.AvailabilityReport {
	rep := domain.AvailabilityReport{WindowStart: start, WindowEnd: end, Availability: math.NaN(), SLATier: "n/a"}
	if !end.After(start) {
		return rep
	}
	window := end.Sub(start).Nanoseconds()

	// Clip segments to window.
	for _, s := range segs {
		a, b := s.Start, s.End
		if a.Before(start) {
			a = start
		}
		if b.After(end) {
			b = end
		}
		if !b.After(a) {
			continue
		}
		ns := b.Sub(a).Nanoseconds()
		if s.Excluded {
			rep.ExcludedNs += ns
			continue
		}
		switch s.State {
		case domain.StateHealthy, domain.StateDegraded:
			rep.UpNs += ns
		case domain.StateDown:
			rep.DownNs += ns
		}
	}

	// Coverage: fraction of the window with a known eligible or excluded state.
	// Unknown gaps reduce coverage; they are not counted as "observed".
	observed := rep.UpNs + rep.DownNs + rep.ExcludedNs
	rep.UnknownNs = window - observed
	rep.Coverage = float64(observed) / float64(window)
	elig := rep.UpNs + rep.DownNs
	if elig == 0 {
		return rep
	}
	rep.Availability = float64(rep.UpNs) / float64(elig)
	rep.SLATier = tierExact(rep.UpNs, elig)
	return rep
}

// tierExact picks the tier from whole nanoseconds, so float rounding can never
// lift a ratio a few nanoseconds short of a tier into it. Each tier minimum is
// a whole number of 1/100000 parts; up*100000 >= elig*parts is tested in 128 bits.
func tierExact(up, elig int64) string {
	if up < 0 || elig <= 0 {
		return "n/a"
	}
	for _, t := range domain.SLATiers {
		parts := uint64(math.Round(t.Min * 100000))
		hiA, loA := bits.Mul64(uint64(up), 100000)
		hiB, loB := bits.Mul64(uint64(elig), parts)
		if hiA > hiB || (hiA == hiB && loA >= loB) {
			return t.Name
		}
	}
	return "<99.5%"
}

// BuildSegments covers [start, end) with segments, in time order and with no
// gap. Each observation moves the state by the daemon's own rule. The state
// lasts until the next observation, but no longer than staleAfter; the rest is
// unknown.
func BuildSegments(start, end time.Time, obs []domain.Observation, failTh, recoverTh int, staleAfter time.Duration) []Segment {
	if staleAfter <= 0 {
		staleAfter = time.Minute * 2
	}
	var segs []Segment
	at := start // the segments reach this far
	extend := func(until time.Time, state domain.CheckState) {
		until = earliest(until, end)
		if !until.After(at) {
			return
		}
		if n := len(segs); n > 0 && segs[n-1].State == state {
			segs[n-1].End = until
		} else {
			segs = append(segs, Segment{Start: at, End: until, State: state})
		}
		at = until
	}
	st := domain.AlertState{State: domain.StateUnknown}
	extendTo := func(t time.Time) {
		extend(earliest(t, st.LastAt.Add(staleAfter)), st.State)
		extend(t, domain.StateUnknown)
	}
	for _, o := range obs {
		extendTo(o.FinishedAt)
		st = domain.ApplyObservation(st, o, failTh, recoverTh)
	}
	extendTo(end)
	return segs
}

// SettlesState reports whether obs, in time order, give the state after them
// whatever came before: a monitor that was down and one that was not end alike.
func SettlesState(obs []domain.Observation, failTh, recoverTh int) bool {
	down, other := domain.AlertState{State: domain.StateDown}, domain.AlertState{}
	for _, o := range obs {
		down = domain.ApplyObservation(down, o, failTh, recoverTh)
		other = domain.ApplyObservation(other, o, failTh, recoverTh)
	}
	return down == other
}

// exclude marks the time of excl in segs, and splits a segment that is only
// partly excluded. Both lists are in the order of their start, so one pass is
// enough. Time that two exclusions cover counts once.
func exclude(segs []Segment, excl []domain.Exclusion) []Segment {
	var out []Segment
	for _, s := range segs {
		for s.End.After(s.Start) {
			for len(excl) > 0 && excl[0].End != nil && !excl[0].End.After(s.Start) {
				excl = excl[1:]
			}
			part := s
			if len(excl) > 0 {
				if e := excl[0]; e.Start.After(s.Start) {
					part.End = earliest(s.End, e.Start)
				} else {
					part.Excluded = true
					if e.End != nil {
						part.End = earliest(s.End, *e.End)
					}
				}
			}
			out = append(out, part)
			s.Start = part.End
		}
	}
	return out
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
