package schedule

import (
	"context"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/probe"
	"netwatch/internal/rollup"
)

// runOne executes a single or spread check and persists via spool→store with a
// detached write context so shutdown cancel does not invent target timeouts mid-write.
func (s *Scheduler) runOne(parent context.Context, m domain.Monitor, ev domain.EffectiveValue) {
	ep, err := s.Store.GetEndpoint(parent, m.EndpointID)
	if err != nil {
		s.Log.Error("endpoint", "err", err, "monitor", m.ID)
		return
	}
	timeout := time.Duration(m.TimeoutNs)
	if timeout <= 0 {
		timeout = ev.Interval
		if timeout > 10*time.Second {
			timeout = 10 * time.Second
		}
	}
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

	// Probe deadline is independent of parent cancel for in-flight completion,
	// but we still respect parent for not starting / spread spacing.
	var probeCtx context.Context
	var cancel context.CancelFunc
	if spreadN > 1 {
		// Whole window budget: interval (capped). Parent cancel yields a partial window
		// (never_attempted) rather than inventing target timeouts.
		budget := ev.Interval
		if budget > 15*time.Minute {
			budget = 15 * time.Minute
		}
		probeCtx, cancel = context.WithTimeout(parent, budget)
	} else {
		// Single probe: detach cancel so SIGTERM mid-RTT does not become a false timeout.
		probeCtx, cancel = context.WithTimeout(context.WithoutCancel(parent), timeout)
	}
	defer cancel()

	// If parent already canceled before start, skip without recording a fake timeout.
	if parent.Err() != nil {
		return
	}

	p, err := s.Probes.Get(spec.Type)
	if err != nil {
		s.persist(parent, m, domain.Observation{
			MonitorID: m.ID, Outcome: domain.OutcomeError, Message: err.Error(), Sent: 1,
			ScheduledAt: scheduled, StartedAt: scheduled, FinishedAt: s.Clock.Now(),
		})
		return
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
	// Parent cancel during single probe: drop (do not blame the target).
	// Spread partial windows with attempted probes are persisted.
	if parent.Err() != nil && spreadN <= 1 {
		s.Log.Info("probe aborted on shutdown", "monitor", m.ID)
		return
	}
	if parent.Err() != nil && obs.Sent == 0 && obs.NeverAttempted == 0 {
		s.Log.Info("probe aborted on shutdown", "monitor", m.ID)
		return
	}
	obs.MonitorID = m.ID
	obs.ScheduledAt = scheduled
	if obs.StartedAt.IsZero() {
		obs.StartedAt = scheduled
	}
	if obs.FinishedAt.IsZero() {
		obs.FinishedAt = s.Clock.Now()
	}
	s.persist(parent, m, obs)
}

func (s *Scheduler) persist(parent context.Context, m domain.Monitor, obs domain.Observation) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
	defer cancel()

	if obs.ID == "" {
		obs.ID = domain.ObservationID(domain.NewID())
	}
	id, err := s.Spool.Accept(writeCtx, obs)
	if err != nil {
		s.Log.Error("spool accept", "err", err)
		return
	}
	obs.ID = id
	if err := s.Store.ApplyObservation(writeCtx, obs); err != nil {
		s.Log.Error("store apply", "err", err)
		return
	}
	if !obs.CollectorSelf {
		prev, _ := s.Store.GetAlertState(writeCtx, m.ID)
		st := domain.ApplyObservation(prev, obs, m.FailThreshold, m.RecoverThreshold)
		_ = s.Store.PutAlertState(writeCtx, st)
		// Always update local state counters; notify/incident suppressed under maint/pause in HandleStateChange.
		if s.OnStateChange != nil && prev.State != st.State {
			// Refresh monitor in case MaintenanceUntil/Paused changed mid-flight.
			if latest, err := s.Store.GetMonitor(writeCtx, m.ID); err == nil {
				m = latest
			}
			s.OnStateChange(writeCtx, m, prev.State, st.State, obs.Message)
		}
	}
	// Roll up into 1m bucket when store supports it.
	if ru, ok := s.Store.(interface {
		MergeRollup(ctx context.Context, b domain.LatencyBucket) error
	}); ok {
		start, end := rollup.Align1m(obs.FinishedAt)
		_ = ru.MergeRollup(writeCtx, rollup.FromObservation(m.ID, start, end, obs))
	}
	if err := s.Spool.Commit(writeCtx, id); err != nil {
		s.Log.Error("spool commit", "err", err)
	}
}
