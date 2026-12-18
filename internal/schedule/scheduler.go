package schedule

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/policy"
	"netwatch/internal/probe"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

// Metrics are bounded-cardinality scheduler signals.
type Metrics struct {
	ActiveWorkers atomic.Int64
	MissedWork    atomic.Int64
	ScheduleLagNs atomic.Int64
	ProbeStarts   atomic.Int64
}

// Scheduler runs bounded, non-overlapping monitor checks.
type Scheduler struct {
	Store   store.Store
	Spool   *spool.Spool
	Probes  *probe.Registry
	Clock   clock.Clock
	Workers int
	Log     *slog.Logger
	Metrics Metrics

	mu      sync.Mutex
	running map[domain.MonitorID]bool
	// lastSlot is the interval index last fired for each monitor (prevents double-fire).
	lastSlot map[domain.MonitorID]int64
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func New(st store.Store, sp *spool.Spool, probes *probe.Registry, clk clock.Clock, workers int, log *slog.Logger) *Scheduler {
	if workers <= 0 {
		workers = 64
	}
	if clk == nil {
		clk = clock.NewReal()
	}
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{
		Store:    st,
		Spool:    sp,
		Probes:   probes,
		Clock:    clk,
		Workers:  workers,
		Log:      log,
		running:  make(map[domain.MonitorID]bool),
		lastSlot: make(map[domain.MonitorID]int64),
	}
}

func (s *Scheduler) Start(ctx context.Context) {
	ctx, s.cancel = context.WithCancel(ctx)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.loop(ctx)
	}()
}

func (s *Scheduler) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

func (s *Scheduler) loop(ctx context.Context) {
	sem := make(chan struct{}, s.Workers)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx, sem)
		}
	}
}

func (s *Scheduler) tick(ctx context.Context, sem chan struct{}) {
	monitors, err := s.Store.ListMonitors(ctx)
	if err != nil {
		s.Log.Error("list monitors", "err", err)
		return
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		s.Log.Error("list groups", "err", err)
		return
	}
	tree, err := policy.NewTree(groups)
	if err != nil {
		s.Log.Error("policy tree", "err", err)
		return
	}
	now := s.Clock.Now()
	for _, m := range monitors {
		if m.Paused {
			continue
		}
		ev := tree.ResolveInterval(m)
		slot := currentSlot(m.ID, now, ev.Interval)
		s.mu.Lock()
		prev, seen := s.lastSlot[m.ID]
		if !seen {
			// Arm without firing: first observation comes from CLI/API check or the next slot.
			// Avoids thundering herd on discover and races with add's immediate check.
			s.lastSlot[m.ID] = slot
			s.mu.Unlock()
			continue
		}
		if slot <= prev {
			s.mu.Unlock()
			continue
		}
		if s.running[m.ID] {
			s.Metrics.MissedWork.Add(1)
			s.mu.Unlock()
			continue
		}
		s.running[m.ID] = true
		s.lastSlot[m.ID] = slot
		s.mu.Unlock()

		select {
		case sem <- struct{}{}:
		default:
			s.Metrics.MissedWork.Add(1)
			s.mu.Lock()
			delete(s.running, m.ID)
			s.lastSlot[m.ID] = prev
			s.mu.Unlock()
			continue
		}

		mon := m
		eff := ev
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-sem }()
			defer func() {
				s.mu.Lock()
				delete(s.running, mon.ID)
				s.mu.Unlock()
			}()
			s.runOne(ctx, mon, eff)
		}()
	}
}

// currentSlot is the interval index for now (after phase offset).
// The scheduler fires when slot advances past lastSlot — no narrow time window,
// so a 200ms ticker cannot starve monitors whose phase falls between ticks.
func currentSlot(id domain.MonitorID, now time.Time, interval time.Duration) int64 {
	if interval <= 0 {
		interval = domain.DefaultInterval
	}
	phase := phaseOffset(id, interval)
	elapsed := now.UnixNano() - phase
	if elapsed < 0 {
		return 0
	}
	return elapsed / int64(interval)
}

func phaseOffset(id domain.MonitorID, interval time.Duration) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return int64(h.Sum64() % uint64(interval))
}

func (s *Scheduler) runOne(ctx context.Context, m domain.Monitor, ev domain.EffectiveValue) {
	ep, err := s.Store.GetEndpoint(ctx, m.EndpointID)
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
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	spec := domain.MonitorSpec{
		MonitorID:      m.ID,
		Name:           m.Name,
		Type:           m.Type,
		Target:         ep.Target,
		IPFamily:       ep.IPFamily,
		Params:         m.Params,
		Interval:       ev.Interval,
		Timeout:        timeout,
		SpreadN:        m.SpreadN,
		IntervalSource: ev.Source,
	}
	scheduled := s.Clock.Now()
	s.Metrics.ScheduleLagNs.Store(0)
	s.Metrics.ActiveWorkers.Add(1)
	s.Metrics.ProbeStarts.Add(1)
	defer s.Metrics.ActiveWorkers.Add(-1)

	obs, err := s.Probes.Check(pctx, spec)
	if err != nil {
		obs = domain.Observation{
			MonitorID: m.ID,
			Outcome:   domain.OutcomeError,
			Message:   err.Error(),
			Sent:      1,
		}
	}
	if obs.ID == "" {
		obs.ID = domain.ObservationID(domain.NewID())
	}
	obs.MonitorID = m.ID
	obs.ScheduledAt = scheduled
	if obs.StartedAt.IsZero() {
		obs.StartedAt = scheduled
	}
	if obs.FinishedAt.IsZero() {
		obs.FinishedAt = s.Clock.Now()
	}

	id, err := s.Spool.Accept(ctx, obs)
	if err != nil {
		s.Log.Error("spool accept", "err", err)
		return
	}
	obs.ID = id
	if err := s.Store.ApplyObservation(ctx, obs); err != nil {
		s.Log.Error("store apply", "err", err)
		return
	}
	if !obs.CollectorSelf {
		st, _ := s.Store.GetAlertState(ctx, m.ID)
		st = domain.ApplyObservation(st, obs, m.FailThreshold, m.RecoverThreshold)
		_ = s.Store.PutAlertState(ctx, st)
	}
	if err := s.Spool.Commit(ctx, id); err != nil {
		s.Log.Error("spool commit", "err", err)
	}
}

// RunOnce forces a single monitor check (CLI/API), with the same no-overlap lock.
func (s *Scheduler) RunOnce(ctx context.Context, id domain.MonitorID) (domain.Observation, error) {
	s.mu.Lock()
	if s.running[id] {
		s.mu.Unlock()
		return domain.Observation{}, fmt.Errorf("monitor %s already running", id)
	}
	s.running[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, id)
		s.mu.Unlock()
	}()

	m, err := s.Store.GetMonitor(ctx, id)
	if err != nil {
		return domain.Observation{}, err
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return domain.Observation{}, err
	}
	tree, err := policy.NewTree(groups)
	if err != nil {
		return domain.Observation{}, err
	}
	ev := tree.ResolveInterval(m)
	s.runOne(ctx, m, ev)
	obs, err := s.Store.ListObservations(ctx, id, 1)
	if err != nil || len(obs) == 0 {
		return domain.Observation{}, err
	}
	return obs[0], nil
}
