package schedule

import (
	"context"
	"errors"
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

// ErrRunning means that a check of the monitor is in progress.
var ErrRunning = errors.New("already running")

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
	// lastInterval is the interval that lastSlot counts in. Slot numbers change
	// scale when the interval changes, so a change re-arms the monitor.
	lastInterval map[domain.MonitorID]time.Duration
	cancel       context.CancelFunc
	wg           sync.WaitGroup

	// OnStateChange notifies when alert state transitions (incidents / notify).
	OnStateChange func(ctx context.Context, m domain.Monitor, prev, next domain.CheckState, msg string)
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
		Store:        st,
		Spool:        sp,
		Probes:       probes,
		Clock:        clk,
		Workers:      workers,
		Log:          log,
		running:      make(map[domain.MonitorID]bool),
		lastSlot:     make(map[domain.MonitorID]int64),
		lastInterval: make(map[domain.MonitorID]time.Duration),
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
			// Forget the slot, so that a resume re-arms the monitor and the
			// paused time does not count as missed work.
			s.mu.Lock()
			delete(s.lastSlot, m.ID)
			s.mu.Unlock()
			continue
		}
		ev := tree.ResolveInterval(m)
		slot := currentSlot(m.ID, now, ev.Interval)
		s.mu.Lock()
		prev, seen := s.lastSlot[m.ID]
		if !seen || s.lastInterval[m.ID] != ev.Interval || slot < prev {
			// Arm without firing: first observation comes from CLI/API check or the next slot.
			// Avoids thundering herd on discover and races with add's immediate check.
			// Also re-arm when the interval changes (slot numbers change scale) or the
			// wall clock steps back (the old slot would hold the monitor until it catches up).
			s.lastSlot[m.ID] = slot
			s.lastInterval[m.ID] = ev.Interval
			s.mu.Unlock()
			continue
		}
		if slot == prev {
			s.mu.Unlock()
			continue
		}
		if s.running[m.ID] {
			// Still in-flight from prior slot — count skipped slots once, not every tick.
			s.Metrics.MissedWork.Add(slot - prev)
			s.lastSlot[m.ID] = slot
			s.mu.Unlock()
			continue
		}
		missed := slot - prev - 1 // slots that ended with no check
		s.running[m.ID] = true
		s.lastSlot[m.ID] = slot
		s.mu.Unlock()

		select {
		case sem <- struct{}{}:
		default:
			// Pool full: try again on the next tick. Count nothing yet: a slot
			// counts as missed only when it has ended with no check.
			s.mu.Lock()
			delete(s.running, m.ID)
			s.lastSlot[m.ID] = prev
			s.mu.Unlock()
			continue
		}
		if missed > 0 {
			s.Metrics.MissedWork.Add(missed)
		}
		s.Metrics.ScheduleLagNs.Store(now.Sub(slotStart(m.ID, slot, ev.Interval)).Nanoseconds())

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
			_ = s.runOne(ctx, mon, eff)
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

// slotStart is the wall time at which slot begins for this monitor.
func slotStart(id domain.MonitorID, slot int64, interval time.Duration) time.Time {
	if interval <= 0 {
		interval = domain.DefaultInterval
	}
	return time.Unix(0, phaseOffset(id, interval)+slot*int64(interval)).UTC()
}

func phaseOffset(id domain.MonitorID, interval time.Duration) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return int64(h.Sum64() % uint64(interval))
}

// RunOnce forces a single monitor check (CLI/API), with the same no-overlap lock.
// It claims the current schedule slot so the ticker does not immediately re-fire.
func (s *Scheduler) RunOnce(ctx context.Context, id domain.MonitorID) (domain.Observation, error) {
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

	s.mu.Lock()
	if s.running[id] {
		s.mu.Unlock()
		return domain.Observation{}, fmt.Errorf("monitor %s %w", id, ErrRunning)
	}
	s.running[id] = true
	s.lastSlot[id] = currentSlot(id, s.Clock.Now(), ev.Interval)
	s.lastInterval[id] = ev.Interval
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, id)
		s.mu.Unlock()
	}()

	// An error here means no new observation was stored: do not return an older one.
	if err := s.runOne(ctx, m, ev); err != nil {
		return domain.Observation{}, err
	}
	obs, err := s.Store.ListObservations(ctx, id, 1)
	if err != nil {
		return domain.Observation{}, err
	}
	if len(obs) == 0 {
		return domain.Observation{}, fmt.Errorf("monitor %s: no observation stored", id)
	}
	return obs[0], nil
}
