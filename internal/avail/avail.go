package avail

import (
	"math"
	"math/bits"
	"time"

	"netwatch/internal/domain"
)

// Segment is a contiguous period with a known check state and optional exclusion.
type Segment struct {
	Start    time.Time
	End      time.Time
	State    domain.CheckState
	Excluded bool // maintenance or paused
}

// Compute walks timeline segments over [start, end) and returns an AvailabilityReport.
// Degraded counts as up. Unknown and excluded are tracked but not in the availability denominator.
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
		default: // unknown, stale → unknown time
			rep.UnknownNs += ns
		}
	}

	// Coverage: fraction of the window with a known eligible or excluded state.
	// Unknown gaps reduce coverage; they are not counted as "observed".
	observed := rep.UpNs + rep.DownNs + rep.ExcludedNs
	if window > 0 {
		rep.Coverage = float64(observed) / float64(window)
	}
	elig := rep.UpNs + rep.DownNs
	if elig == 0 {
		return rep
	}
	rep.Availability = float64(rep.UpNs) / float64(elig)
	rep.SLATier = tierExact(rep.UpNs, elig)
	return rep
}

// Tier returns the best SLA tier the ratio meets without rounding up.
// It compares the raw ratio with each tier's minimum, with no tolerance.
func Tier(ratio float64) string {
	if math.IsNaN(ratio) {
		return "n/a"
	}
	for _, t := range domain.SLATiers {
		if ratio >= t.Min {
			return t.Name
		}
	}
	return "<99.5%"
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

// BuildSegments from ordered observations and alert-state transitions.
// Each observation's FinishedAt starts a state that lasts until the next observation
// or staleAfter, whichever comes first. Gaps become unknown. Maint windows are excluded.
func BuildSegments(
	start, end time.Time,
	obs []domain.Observation,
	states []stateAt,
	maint []TimeRange,
	paused []TimeRange,
	staleAfter time.Duration,
) []Segment {
	if staleAfter <= 0 {
		staleAfter = time.Minute * 2
	}
	type edge struct {
		t     time.Time
		state domain.CheckState
	}
	var edges []edge
	for _, o := range obs {
		st := domain.StateUnknown
		for i := len(states) - 1; i >= 0; i-- {
			if !states[i].At.After(o.FinishedAt) {
				st = states[i].State
				break
			}
		}
		// Derive from outcome if no explicit state trail.
		if st == domain.StateUnknown || st == "" {
			switch o.Outcome {
			case domain.OutcomeOK:
				st = domain.StateHealthy
			case domain.OutcomeDegraded:
				st = domain.StateDegraded
			case domain.OutcomeFail, domain.OutcomeTimeout, domain.OutcomeError:
				st = domain.StateDown
			}
		}
		edges = append(edges, edge{t: o.FinishedAt, state: st})
	}
	var segs []Segment
	for i, e := range edges {
		segStart := e.t
		segEnd := end
		if i+1 < len(edges) {
			segEnd = edges[i+1].t
		}
		staleEnd := segStart.Add(staleAfter)
		if staleEnd.Before(segEnd) {
			segs = append(segs, Segment{Start: segStart, End: staleEnd, State: e.state})
			segs = append(segs, Segment{Start: staleEnd, End: segEnd, State: domain.StateUnknown})
		} else {
			segs = append(segs, Segment{Start: segStart, End: segEnd, State: e.state})
		}
	}
	if len(edges) == 0 {
		segs = append(segs, Segment{Start: start, End: end, State: domain.StateUnknown})
	} else if edges[0].t.After(start) {
		segs = append([]Segment{{Start: start, End: edges[0].t, State: domain.StateUnknown}}, segs...)
	}

	// Apply exclusions (maintenance / pause) by splitting.
	for _, r := range append(append([]TimeRange{}, maint...), paused...) {
		segs = applyExclude(segs, r)
	}
	return segs
}

type stateAt struct {
	At    time.Time
	State domain.CheckState
}

// TimeRange is a half-open interval.
type TimeRange struct {
	Start time.Time
	End   time.Time
}

func applyExclude(segs []Segment, r TimeRange) []Segment {
	var out []Segment
	for _, s := range segs {
		if !r.End.After(s.Start) || !r.Start.Before(s.End) {
			out = append(out, s)
			continue
		}
		if s.Start.Before(r.Start) {
			out = append(out, Segment{Start: s.Start, End: r.Start, State: s.State, Excluded: s.Excluded})
		}
		a, b := s.Start, s.End
		if a.Before(r.Start) {
			a = r.Start
		}
		if b.After(r.End) {
			b = r.End
		}
		if b.After(a) {
			out = append(out, Segment{Start: a, End: b, State: s.State, Excluded: true})
		}
		if s.End.After(r.End) {
			out = append(out, Segment{Start: r.End, End: s.End, State: s.State, Excluded: s.Excluded})
		}
	}
	return out
}

// FromObservations is a simpler path used by tests: apply consecutive thresholds
// to build a state trail, then Compute.
func FromObservations(start, end time.Time, obs []domain.Observation, failTh, recoverTh int, staleAfter time.Duration, maint, paused []TimeRange) domain.AvailabilityReport {
	var st domain.AlertState
	var trail []stateAt
	for _, o := range obs {
		st = domain.ApplyObservation(st, o, failTh, recoverTh)
		trail = append(trail, stateAt{At: o.FinishedAt, State: st.State})
	}
	segs := BuildSegments(start, end, obs, trail, maint, paused, staleAfter)
	return Compute(start, end, segs)
}
