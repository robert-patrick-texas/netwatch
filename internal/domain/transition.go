package domain

import "time"

// Defaults for consecutive thresholds.
const (
	DefaultFailThreshold    = 3
	DefaultRecoverThreshold = 2
)

// StateChange is what one result did to the state of its monitor.
type StateChange struct {
	Prev, Next CheckState
	Message    string
	At         time.Time // when the check finished
	// More means that newer results of the monitor wait to be stored.
	More bool
}

// Bad reports whether a monitor in this state has an incident.
func (s CheckState) Bad() bool { return s == StateDown || s == StateDegraded }

// ApplyObservation updates alert state from a new observation.
// Maintenance and pause are caller concerns (scheduling / notify).
func ApplyObservation(s AlertState, obs Observation, failTh, recoverTh int) AlertState {
	if failTh <= 0 {
		failTh = DefaultFailThreshold
	}
	if recoverTh <= 0 {
		recoverTh = DefaultRecoverThreshold
	}
	if s.State == "" {
		s.State = StateUnknown
	}
	s.MonitorID = obs.MonitorID
	s.LastOutcome = obs.Outcome
	s.LastAt = obs.FinishedAt
	s.UpdatedAt = obs.FinishedAt

	switch obs.Outcome {
	case OutcomeOK:
		s.ConsecutiveOK++
		s.ConsecutiveFail = 0
		switch s.State {
		case StateDown:
			if s.ConsecutiveOK >= recoverTh {
				s.State = StateHealthy
			}
		default:
			s.State = StateHealthy
		}
	case OutcomeDegraded:
		s.ConsecutiveOK = 0
		s.ConsecutiveFail = 0
		if s.State != StateDown {
			s.State = StateDegraded
		}
	default: // fail, timeout, error
		s.ConsecutiveFail++
		s.ConsecutiveOK = 0
		if s.ConsecutiveFail >= failTh {
			s.State = StateDown
		}
		// Collector-side permission/config errors stay distinguishable via LastOutcome=error
		// and observation.Message; state still tracks consecutive failures.
	}
	return s
}

// MarkStale sets stale if last observation is older than after.
func MarkStale(s AlertState, now time.Time, after time.Duration) AlertState {
	if s.LastAt.IsZero() {
		s.State = StateUnknown
		return s
	}
	if now.Sub(s.LastAt) > after && s.State != StateUnknown {
		s.State = StateStale
	}
	return s
}
