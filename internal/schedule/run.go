package schedule

import (
	"context"
	"errors"
	"fmt"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/probe"
	"netwatch/internal/rollup"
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
// It returns an error when no observation was stored.
func (s *Scheduler) runOne(parent context.Context, m domain.Monitor, ev domain.EffectiveValue) error {
	ep, err := s.Store.GetEndpoint(parent, m.EndpointID)
	if err != nil {
		s.Log.Error("endpoint", "err", err, "monitor", m.ID)
		return fmt.Errorf("monitor %s endpoint: %w", m.ID, err)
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
		return errAborted
	}

	p, err := s.Probes.Get(spec.Type)
	if err != nil {
		return s.persist(parent, m, domain.Observation{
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
	// Parent cancel during single probe: drop (do not blame the target).
	// Spread partial windows with attempted probes are persisted.
	if parent.Err() != nil && spreadN <= 1 {
		s.Log.Info("probe aborted on shutdown", "monitor", m.ID)
		return errAborted
	}
	// A spread window cut short before any probe finished has nothing to report.
	if parent.Err() != nil && obs.Sent == 0 {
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
	return s.persist(parent, m, obs)
}

// persist stores obs through the spool and the store. It returns an error when
// the observation did not reach the store.
func (s *Scheduler) persist(parent context.Context, m domain.Monitor, obs domain.Observation) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
	defer cancel()

	if obs.ID == "" {
		obs.ID = domain.ObservationID(domain.NewID())
	}
	id, err := s.Spool.Accept(writeCtx, obs)
	if err != nil {
		s.Log.Error("spool accept", "err", err)
		return fmt.Errorf("spool accept: %w", err)
	}
	obs.ID = id
	if err := s.apply(writeCtx, m, obs); err != nil {
		s.Log.Error("store apply", "err", err)
		return fmt.Errorf("store apply: %w", err)
	}
	if !obs.CollectorSelf {
		prev, err := s.Store.GetAlertState(writeCtx, m.ID)
		if err != nil {
			// Without the stored counters the thresholds would restart from zero
			// and could report a false recovery. Leave the state as it is.
			s.Log.Error("alert state read", "err", err, "monitor", m.ID)
		} else {
			s.advanceState(writeCtx, m, prev, obs)
		}
	}
	if err := s.Spool.Commit(writeCtx, id); err != nil {
		s.Log.Error("spool commit", "err", err)
	}
	return nil
}

// apply stores obs and adds it to its 1m bucket. A store that can do both in
// one transaction does, so a replay of a stored observation counts once.
func (s *Scheduler) apply(ctx context.Context, m domain.Monitor, obs domain.Observation) error {
	start, end := rollup.Align1m(obs.FinishedAt)
	b := rollup.FromObservation(m.ID, start, end, obs)
	if ar, ok := s.Store.(interface {
		ApplyObservationRollup(ctx context.Context, obs domain.Observation, b domain.LatencyBucket) (bool, error)
	}); ok {
		_, err := ar.ApplyObservationRollup(ctx, obs, b)
		return err
	}
	if err := s.Store.ApplyObservation(ctx, obs); err != nil {
		return err
	}
	if ru, ok := s.Store.(interface {
		MergeRollup(ctx context.Context, b domain.LatencyBucket) error
	}); ok {
		if err := ru.MergeRollup(ctx, b); err != nil {
			s.Log.Error("rollup merge", "err", err, "monitor", m.ID)
		}
	}
	return nil
}

// advanceState applies obs to the alert state and reports a change of state.
func (s *Scheduler) advanceState(writeCtx context.Context, m domain.Monitor, prev domain.AlertState, obs domain.Observation) {
	st := domain.ApplyObservation(prev, obs, m.FailThreshold, m.RecoverThreshold)
	if err := s.Store.PutAlertState(writeCtx, st); err != nil {
		s.Log.Error("alert state write", "err", err, "monitor", m.ID)
	}
	// Notify and incidents are suppressed under maintenance or pause in HandleStateChange.
	if s.OnStateChange != nil && prev.State != st.State {
		// Refresh monitor in case MaintenanceUntil/Paused changed mid-flight.
		if latest, err := s.Store.GetMonitor(writeCtx, m.ID); err == nil {
			m = latest
		}
		s.OnStateChange(writeCtx, m, prev.State, st.State, obs.Message)
	}
}
