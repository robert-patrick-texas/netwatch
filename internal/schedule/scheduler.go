package schedule

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"slices"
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
	// ScheduleLagNs is the longest time that a check had been due, in the last
	// pass with a due check. A check that still waits for a worker counts too:
	// else a stuck pool, which starts nothing, would look healthy.
	ScheduleLagNs atomic.Int64
	ProbeStarts   atomic.Int64
	// GroupProblems counts the bad groups that the last pass worked around.
	GroupProblems atomic.Int64
}

// slotMark is the slot a monitor last took. Slot numbers change scale with the
// interval, so a mark holds for one interval only.
type slotMark struct {
	slot     int64
	interval time.Duration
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

	mu sync.Mutex
	// running holds the monitors with a check in progress, and its result from the
	// moment when there is one.
	running map[domain.MonitorID]domain.ObservationID
	marks   map[domain.MonitorID]slotMark

	// Every check runs on ctx, which only Stop ends. mu guards the end, so that
	// no check starts after it.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	readFailed atomic.Bool // the last read of the config failed
	// Only tick uses these two: the last config that could be read, and what the
	// log already says, so that a tick does not say it again.
	config        config
	groupProblems []string

	// recording holds one token, which lets one result at a time into the store,
	// so that the results of a monitor stay in order.
	recording chan struct{}
	downMu    sync.Mutex
	down      chan struct{} // closed while the last write failed, and the database was at fault
	stored    atomic.Int64  // results stored by this run
	// Only Replay uses these three.
	faults          map[domain.MonitorID]int // database faults in a row
	refusals        map[domain.ObservationID]refusal
	refusedMonitors map[domain.MonitorID]*refusedMonitor

	// OnStateChange keeps the incidents. It runs in the transaction st that
	// stores the result, at each change of state and for each result that keeps
	// a monitor down or degraded.
	OnStateChange func(ctx context.Context, st store.Store, m domain.Monitor, c domain.StateChange) error
}

// config is what the checks need from the store. They go on with the last one
// while the database is down.
type config struct {
	monitors  []domain.Monitor
	groups    []domain.Group
	endpoints map[domain.EndpointID]domain.Endpoint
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
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		Store:           st,
		Spool:           sp,
		Probes:          probes,
		Clock:           clk,
		Workers:         workers,
		Log:             log,
		running:         make(map[domain.MonitorID]domain.ObservationID),
		marks:           make(map[domain.MonitorID]slotMark),
		ctx:             ctx,
		cancel:          cancel,
		recording:       make(chan struct{}, 1),
		down:            make(chan struct{}),
		faults:          make(map[domain.MonitorID]int),
		refusals:        make(map[domain.ObservationID]refusal),
		refusedMonitors: make(map[domain.MonitorID]*refusedMonitor),
	}
}

// Start runs the checks, and the replay of the results that wait in the spool,
// until ctx ends or Stop is called.
func (s *Scheduler) Start(ctx context.Context) {
	context.AfterFunc(ctx, s.cancel)
	s.wg.Go(func() { s.loop(s.ctx) })
	s.wg.Go(func() { s.replayLoop(s.ctx) })
}

// Stop ends the checks and waits for them.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

// free lets the next check of a monitor run.
func (s *Scheduler) free(id domain.MonitorID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, id)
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

// turn is a check that is due. since is when it became due.
type turn struct {
	monitor domain.Monitor
	eff     domain.EffectiveValue
	mark    slotMark
	missed  int64 // slots that ended with no check
	since   time.Time
}

func (s *Scheduler) tick(ctx context.Context, sem chan struct{}) {
	cfg := s.readConfig(ctx)
	if ctx.Err() != nil {
		return
	}
	tree, problems := policy.TolerantTree(cfg.groups)
	s.reportGroupProblems(problems)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Clock.Now()
	due := s.dueTurns(cfg.monitors, tree, now)
	if len(due) == 0 {
		return
	}
	// The longest wait goes first. Else, while the pool is full, the order of
	// the list decides, and the same monitors wait each time.
	slices.SortStableFunc(due, func(a, b turn) int { return a.since.Compare(b.since) })
	s.Metrics.ScheduleLagNs.Store(now.Sub(due[0].since).Nanoseconds())
	// Only a tick takes workers, so the free ones stay free until the loop below.
	// The checks that get none keep their marks and their place for the next tick.
	// They count nothing yet: a slot is missed only when it has ended with no check.
	for _, t := range due[:min(len(due), cap(sem)-len(sem))] {
		id := t.monitor.ID
		sem <- struct{}{}
		s.running[id] = ""
		s.marks[id] = t.mark
		s.Metrics.MissedWork.Add(t.missed)
		s.wg.Go(func() {
			defer func() { s.free(id); <-sem }()
			ep, ok := cfg.endpoints[t.monitor.EndpointID]
			if !ok {
				s.Log.Error("the monitor has no endpoint in the database", "monitor", id)
				return
			}
			_ = s.runOne(ctx, t.monitor, ep, t.eff)
		})
	}
}

// readTimeout limits the reads before a check, so that a database that hangs
// delays the checks and does not stop them.
const readTimeout = 5 * time.Second

// readConfig returns the config, or the last one that could be read: a target can
// fail while the database is down.
func (s *Scheduler) readConfig(parent context.Context) config {
	ctx, cancel := context.WithTimeout(parent, readTimeout)
	defer cancel()
	// The endpoints come first: a monitor that goes in between is then not in the
	// list, and one that comes in between runs no check yet.
	cfg := config{endpoints: map[domain.EndpointID]domain.Endpoint{}}
	eps, err := s.Store.ListEndpoints(ctx)
	for _, ep := range eps {
		cfg.endpoints[ep.ID] = ep
	}
	if err == nil {
		cfg.monitors, err = s.Store.ListMonitors(ctx)
	}
	if err == nil {
		cfg.groups, err = s.Store.ListGroups(ctx)
	}
	switch {
	case err == nil:
		s.config = cfg
		if s.readFailed.Load() {
			s.Log.Info("the monitors and groups can be read again")
		}
	case !s.readFailed.Load() && parent.Err() == nil:
		s.Log.Error("cannot read the monitors and groups; the checks go on with the last known ones", "err", err, "monitors", len(s.config.monitors))
	}
	s.readFailed.Store(err != nil)
	return s.config
}

// DatabaseDown reports whether the last read or write of the database failed.
// The checks go on then, and their results wait in the spool.
func (s *Scheduler) DatabaseDown() bool { return s.readFailed.Load() || isClosed(s.storeDown()) }

// reportGroupProblems logs a problem when it appears and when it is gone, not
// at every tick.
func (s *Scheduler) reportGroupProblems(problems []string) {
	for _, p := range problems {
		if !slices.Contains(s.groupProblems, p) {
			s.Log.Warn("group problem; the monitors still run", "problem", p)
		}
	}
	for _, p := range s.groupProblems {
		if !slices.Contains(problems, p) {
			s.Log.Info("group problem is gone", "problem", p)
		}
	}
	s.groupProblems = problems
	s.Metrics.GroupProblems.Store(int64(len(problems)))
}

// dueTurns returns the checks that are due now, and makes the marks new: a
// paused or deleted monitor keeps none. So a resume arms the monitor again, and
// the paused time is not missed work. The caller holds s.mu.
func (s *Scheduler) dueTurns(monitors []domain.Monitor, tree *policy.Tree, now time.Time) []turn {
	old := s.marks
	s.marks = make(map[domain.MonitorID]slotMark, len(monitors))
	var due []turn
	for _, m := range monitors {
		if m.Paused {
			continue
		}
		eff := tree.ResolveInterval(m)
		mark := slotMark{currentSlot(m.ID, now, eff.Interval), eff.Interval}
		prev, seen := old[m.ID]
		_, busy := s.running[m.ID]
		switch {
		case !seen || prev.interval != mark.interval || mark.slot < prev.slot:
			// Arm without firing: first observation comes from CLI/API check or the next slot.
			// Avoids thundering herd on discover and races with add's immediate check.
			// Also re-arm when the interval changes (slot numbers change scale) or the
			// wall clock steps back (the old slot would hold the monitor until it catches up).
		case mark.slot > prev.slot && busy:
			// Still in-flight from prior slot: count skipped slots once, not every tick.
			s.Metrics.MissedWork.Add(mark.slot - prev.slot)
		case mark.slot > prev.slot:
			due = append(due, turn{m, eff, mark, mark.slot - prev.slot - 1, slotStart(m.ID, prev.slot+1, mark.interval)})
			mark = prev // until it has a worker
		}
		s.marks[m.ID] = mark
	}
	return due
}

// currentSlot is the interval index for now (after phase offset).
// The scheduler fires when slot advances past the monitor's mark, with no narrow time window,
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
// The end of ctx ends only the wait for the answer: the check has its slot, so
// its result must count.
func (s *Scheduler) RunOnce(ctx context.Context, id domain.MonitorID) (domain.Observation, error) {
	m, err := s.Store.GetMonitor(ctx, id)
	if err != nil {
		return domain.Observation{}, err
	}
	ep, err := s.Store.GetEndpoint(ctx, m.EndpointID)
	if err != nil {
		return domain.Observation{}, fmt.Errorf("monitor %s endpoint: %w", id, err)
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return domain.Observation{}, err
	}
	tree, _ := policy.TolerantTree(groups)
	ev := tree.ResolveInterval(m)

	done := make(chan error, 1)
	if err := s.claim(id, ev.Interval, func() {
		err := s.runOne(s.ctx, m, ep, ev)
		s.free(id)
		done <- err
	}); err != nil {
		return domain.Observation{}, err
	}
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	// An error here means no new observation was stored: do not return an older one.
	if err != nil {
		return domain.Observation{}, err
	}
	obs, err := s.Store.ListObservations(ctx, id, 1)
	if err != nil {
		return domain.Observation{}, err
	}
	if len(obs) == 0 { // runOne stored one, so a delete came in between
		return domain.Observation{}, fmt.Errorf("monitor %s: %w", id, store.ErrNoMonitor)
	}
	return obs[0], nil
}

// claim takes the current slot of a monitor and starts check, unless a check of
// the monitor runs or the scheduler stops.
func (s *Scheduler) claim(id domain.MonitorID, interval time.Duration, check func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return errAborted
	}
	if _, busy := s.running[id]; busy {
		return fmt.Errorf("monitor %s %w", id, ErrRunning)
	}
	s.running[id] = ""
	s.marks[id] = slotMark{currentSlot(id, s.Clock.Now(), interval), interval}
	s.wg.Go(check)
	return nil
}
