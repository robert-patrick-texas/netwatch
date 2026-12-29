package schedule

import (
	"context"
	"errors"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/probe"
)

// errAborted means shutdown stopped a check before it had a result to store.
var errAborted = errors.New("check aborted on shutdown")

// defaultTimeout is the per-check timeout when the monitor sets none.
const defaultTimeout = 10 * time.Second

// checkTimeout is the per-check deadline: min(interval, configured timeout).
// A monitor with no timeout of its own uses defaultTimeout.
func checkTimeout(configured, interval time.Duration) time.Duration {
	t := configured
	if t <= 0 {
		t = defaultTimeout
	}
	if interval > 0 && t > interval {
		t = interval
	}
	return t
}

// runOne executes a single or spread check and persists via spool→store with a
// detached write context so shutdown cancel does not invent target timeouts mid-write.
// It returns an error when the observation is not in the store. Only a shutdown
// ends parent.
func (s *Scheduler) runOne(parent context.Context, m domain.Monitor, ep domain.Endpoint, ev domain.EffectiveValue) error {
	if parent.Err() != nil {
		return errAborted // before a check starts, a shutdown stops it with no result
	}
	timeout := checkTimeout(time.Duration(m.TimeoutNs), ev.Interval)
	spreadN := m.SpreadN
	if spreadN <= 0 {
		spreadN = 1
	}

	spec := domain.MonitorSpec{
		MonitorID:      m.ID,
		Name:           m.Name,
		Type:           m.Type,
		Target:         ep.Target,
		IPFamily:       ep.IPFamily,
		Params:         m.Params,
		Interval:       ev.Interval,
		Timeout:        timeout,
		SpreadN:        spreadN,
		IntervalSource: ev.Source,
	}
	scheduled := s.Clock.Now()
	s.Metrics.ActiveWorkers.Add(1)
	s.Metrics.ProbeStarts.Add(1)
	defer s.Metrics.ActiveWorkers.Add(-1)

	limit := timeout
	if spreadN > 1 {
		limit = min(ev.Interval, 15*time.Minute) // the whole window
	}
	probeCtx, cancel := context.WithTimeout(parent, limit)
	defer cancel()

	p, err := s.Probes.Get(spec.Type)
	if err != nil {
		return s.persist(parent, domain.Observation{
			MonitorID: m.ID, Outcome: domain.OutcomeError, Message: err.Error(), Sent: 1,
			ScheduledAt: scheduled, StartedAt: scheduled, FinishedAt: s.Clock.Now(),
		})
	}

	var obs domain.Observation
	if spreadN > 1 {
		obs, err = probe.CheckSpread(probeCtx, p, spec)
	} else {
		obs, err = p.Check(probeCtx, spec)
	}
	if err != nil {
		obs = domain.Observation{
			MonitorID: m.ID, Outcome: domain.OutcomeError, Message: err.Error(), Sent: 1,
		}
	}
	// A shutdown cut the check short: do not blame the target. Only a spread
	// window has something to report, when at least one of its probes ended.
	if parent.Err() != nil && (spreadN <= 1 || obs.Sent == 0) {
		s.Log.Info("probe aborted on shutdown", "monitor", m.ID)
		return errAborted
	}
	obs.MonitorID = m.ID
	obs.ScheduledAt = scheduled
	if obs.StartedAt.IsZero() {
		obs.StartedAt = scheduled
	}
	if obs.FinishedAt.IsZero() {
		obs.FinishedAt = s.Clock.Now()
	}
	return s.persist(parent, obs)
}
