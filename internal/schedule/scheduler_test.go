package schedule

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/probe"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

// fakeProbe records each check. With block set, a check waits until block is
// closed or its context ends.
type fakeProbe struct {
	typ     domain.CheckType
	outcome domain.Outcome
	block   chan struct{}
	started chan struct{}

	mu    sync.Mutex
	specs []domain.MonitorSpec
}

func (f *fakeProbe) Type() domain.CheckType {
	if f.typ == "" {
		return domain.CheckTCP
	}
	return f.typ
}

func (f *fakeProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return domain.Observation{Outcome: domain.OutcomeTimeout, Sent: 1, Timeouts: 1}, nil
		}
	}
	out := f.outcome
	if out == "" {
		out = domain.OutcomeOK
	}
	o := domain.Observation{Outcome: out, Sent: 1, FinishedAt: time.Now().UTC()}
	if out == domain.OutcomeOK {
		o.OK = 1
		o.RTTsNs = []int64{int64(time.Millisecond)}
	}
	return o, nil
}

func (f *fakeProbe) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.specs)
}

func (f *fakeProbe) lastSpec() domain.MonitorSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.specs[len(f.specs)-1]
}

var t0 = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

func newTestScheduler(t testing.TB, workers int, probes ...probe.Probe) (*Scheduler, *clock.Fake, *store.SQLite) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sp, err := spool.Open(filepath.Join(dir, "spool"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sp.Close() })
	clk := clock.NewFake(t0)
	s := New(st, sp, probe.NewRegistry(probes...), clk, workers, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, clk, st
}

func addMonitor(t testing.TB, st store.Store, id domain.MonitorID, edit func(*domain.Monitor)) domain.Monitor {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertHost(ctx, domain.Host{ID: "h1", Name: "h1", CreatedAt: t0, UpdatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	ep := domain.Endpoint{ID: domain.EndpointID("e-" + id), HostID: "h1", Name: string(id),
		Target: "192.0.2.10:80", IPFamily: domain.IPAny, CreatedAt: t0, UpdatedAt: t0}
	if err := st.UpsertEndpoint(ctx, ep); err != nil {
		t.Fatal(err)
	}
	m := domain.Monitor{ID: id, EndpointID: ep.ID, PrimaryGroup: "root", Name: string(id),
		Type: domain.CheckTCP, IntervalNs: int64(10 * time.Second), CreatedAt: t0, UpdatedAt: t0}
	if edit != nil {
		edit(&m)
	}
	if err := st.UpsertMonitor(ctx, m); err != nil {
		t.Fatal(err)
	}
	return m
}

// tickOnce runs one scheduler pass and waits for the checks it started.
func tickOnce(s *Scheduler, sem chan struct{}) {
	s.tick(context.Background(), sem)
	s.wg.Wait()
}

func TestTickArmsThenFiresOncePerSlot(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)

	tickOnce(s, sem)
	if p.calls() != 0 {
		t.Fatalf("first sight must arm without firing, got %d calls", p.calls())
	}
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	tickOnce(s, sem) // same slot: no second check
	if p.calls() != 1 {
		t.Fatalf("want 1 check in the new slot, got %d", p.calls())
	}
	if got := s.Metrics.MissedWork.Load(); got != 0 {
		t.Fatalf("missed work = %d", got)
	}
	obs, err := st.ListObservations(context.Background(), "m1", 10)
	if err != nil || len(obs) != 1 || obs[0].Outcome != domain.OutcomeOK {
		t.Fatalf("stored %+v err=%v", obs, err)
	}
}

func TestTickNoBurstAfterClockJump(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	clk.Advance(10 * 10 * time.Second) // ten slots at once
	tickOnce(s, sem)
	if p.calls() != 1 {
		t.Fatalf("want one check after the jump, got %d", p.calls())
	}
	if got := s.Metrics.MissedWork.Load(); got != 9 {
		t.Fatalf("missed work = %d, want 9", got)
	}
}

func TestTickNoBurstAfterRestart(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	// A new scheduler on the same store is a restart: it arms first.
	s2 := New(s.Store, s.Spool, s.Probes, clk, 4, s.Log)
	clk.Advance(time.Hour)
	tickOnce(s2, sem)
	if p.calls() != 1 || s2.Metrics.MissedWork.Load() != 0 {
		t.Fatalf("restart fired: calls=%d missed=%d", p.calls(), s2.Metrics.MissedWork.Load())
	}
}

func TestTickClockStepBackDoesNotStall(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	clk.Set(clk.Now().Add(-time.Hour)) // wall clock steps back an hour
	tickOnce(s, sem)
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	if p.calls() != 2 {
		t.Fatalf("monitor stalled after the clock stepped back: %d checks, want 2", p.calls())
	}
}

func TestTickIntervalChangeReArms(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	m := addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)

	// Longer interval: slot numbers shrink. The monitor must keep running.
	m.IntervalNs = int64(time.Minute)
	if err := st.UpsertMonitor(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	tickOnce(s, sem) // re-arms
	clk.Advance(time.Minute)
	tickOnce(s, sem)
	if p.calls() != 2 {
		t.Fatalf("monitor stopped after its interval grew: %d checks, want 2", p.calls())
	}
	if got := p.lastSpec().Interval; got != time.Minute {
		t.Fatalf("spec interval = %v", got)
	}

	// Shorter interval: slot numbers grow. That is not missed work.
	m.IntervalNs = int64(10 * time.Second)
	if err := st.UpsertMonitor(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	tickOnce(s, sem)
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	if p.calls() != 3 {
		t.Fatalf("want 3 checks, got %d", p.calls())
	}
	if got := s.Metrics.MissedWork.Load(); got != 0 {
		t.Fatalf("interval change counted %d missed checks", got)
	}
}

func TestTickPauseAndResume(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	ctx := context.Background()
	tickOnce(s, sem)
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)

	if err := st.SetPaused(ctx, "m1", true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		clk.Advance(10 * time.Second)
		tickOnce(s, sem)
	}
	if p.calls() != 1 {
		t.Fatalf("paused monitor ran: %d checks", p.calls())
	}
	if err := st.SetPaused(ctx, "m1", false); err != nil {
		t.Fatal(err)
	}
	tickOnce(s, sem) // re-arms
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	if p.calls() != 2 {
		t.Fatalf("resumed monitor: %d checks, want 2", p.calls())
	}
	if got := s.Metrics.MissedWork.Load(); got != 0 {
		t.Fatalf("paused time counted as %d missed checks", got)
	}
}

func TestTickNoOverlapCountsMissedWork(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 8)}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	ctx := context.Background()
	s.tick(ctx, sem)
	clk.Advance(10 * time.Second)
	s.tick(ctx, sem)
	<-p.started
	for i := 0; i < 3; i++ {
		clk.Advance(10 * time.Second)
		s.tick(ctx, sem)
		s.tick(ctx, sem) // a second tick in the same slot counts nothing more
	}
	if got := s.Metrics.MissedWork.Load(); got != 3 {
		t.Fatalf("missed work = %d, want 3", got)
	}
	if got := s.Metrics.ActiveWorkers.Load(); got != 1 {
		t.Fatalf("active workers = %d, want 1", got)
	}
	close(p.block)
	s.wg.Wait()
	if p.calls() != 1 {
		t.Fatalf("overlapping checks: %d", p.calls())
	}
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	if p.calls() != 2 {
		t.Fatalf("no check after the slow one ended: %d", p.calls())
	}
}

func TestTickFullPoolRetriesWithoutCounting(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 8)}
	s, clk, st := newTestScheduler(t, 1, p)
	addMonitor(t, st, "m1", nil)
	addMonitor(t, st, "m2", nil)
	sem := make(chan struct{}, s.Workers)
	ctx := context.Background()
	s.tick(ctx, sem)
	clk.Advance(10 * time.Second)
	s.tick(ctx, sem) // one monitor takes the only worker, the other waits
	<-p.started
	s.tick(ctx, sem) // waiting is not missed work
	s.tick(ctx, sem)
	if got := s.Metrics.MissedWork.Load(); got != 0 {
		t.Fatalf("missed work while waiting for a worker = %d, want 0", got)
	}
	// The next slot: the running monitor overlaps it (1 missed); the waiting
	// monitor's first slot has now ended with no check, but it still has no worker.
	clk.Advance(10 * time.Second)
	s.tick(ctx, sem)
	s.tick(ctx, sem)
	if got := s.Metrics.MissedWork.Load(); got != 1 {
		t.Fatalf("missed work = %d, want 1", got)
	}
	close(p.block)
	s.wg.Wait()
	// A worker is free: the waiting monitor runs now and counts its lost slot.
	tickOnce(s, sem)
	if p.calls() != 2 {
		t.Fatalf("checks = %d, want 2", p.calls())
	}
	if got := s.Metrics.MissedWork.Load(); got != 2 {
		t.Fatalf("missed work = %d, want 2", got)
	}
}

// TestTickFullPoolIsFair gives the pool half the workers it needs. Each
// monitor must get the same number of checks.
func TestTickFullPoolIsFair(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 1, p)
	ids := []domain.MonitorID{"m1", "m2", "m3", "m4"}
	for _, id := range ids {
		addMonitor(t, st, id, nil)
	}
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	for range 8 {
		clk.Advance(10 * time.Second)
		tickOnce(s, sem) // one worker: one check for each tick
		tickOnce(s, sem)
	}
	got := map[domain.MonitorID]int{}
	for _, spec := range p.specs {
		got[spec.MonitorID]++
	}
	for _, id := range ids {
		if got[id] != 4 {
			t.Fatalf("checks for each monitor = %v, want 4 each", got)
		}
	}
}

// TestTickRecordsScheduleLag checks that the lag is the longest one of the pass.
func TestTickRecordsScheduleLag(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	const iv = 10 * time.Second
	addMonitor(t, st, "m1", nil)
	addMonitor(t, st, "m2", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	clk.Advance(iv)
	var want time.Duration
	for _, id := range []domain.MonitorID{"m1", "m2"} {
		want = max(want, clk.Now().Sub(slotStart(id, currentSlot(id, clk.Now(), iv), iv)))
	}
	tickOnce(s, sem)
	if got := time.Duration(s.Metrics.ScheduleLagNs.Load()); p.calls() != 2 || got != want {
		t.Fatalf("lag = %v after %d checks, want %v after 2", got, p.calls(), want)
	}
	tickOnce(s, sem) // starts nothing: the lag stays
	if got := time.Duration(s.Metrics.ScheduleLagNs.Load()); got != want {
		t.Fatalf("lag = %v after an idle tick, want %v", got, want)
	}
}

// TestTickLagCountsWaitingChecks checks that the lag grows while a slow check
// holds the only worker, although no pass starts a check.
func TestTickLagCountsWaitingChecks(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 2)}
	s, clk, st := newTestScheduler(t, 1, p)
	const iv = 10 * time.Second
	addMonitor(t, st, "m1", nil)
	addMonitor(t, st, "m2", nil)
	sem := make(chan struct{}, s.Workers)
	ctx := context.Background()
	s.tick(ctx, sem)
	clk.Advance(iv)
	s.tick(ctx, sem)
	<-p.started
	waiting := domain.MonitorID("m1")
	if p.lastSpec().MonitorID == waiting {
		waiting = "m2"
	}
	due := slotStart(waiting, currentSlot(waiting, clk.Now(), iv), iv)
	clk.Advance(5 * iv)
	s.tick(ctx, sem)
	if got, want := time.Duration(s.Metrics.ScheduleLagNs.Load()), clk.Now().Sub(due); got != want {
		t.Errorf("lag = %v while %s waits, want %v", got, waiting, want)
	}
	close(p.block)
	s.wg.Wait()
}

// configStore gives the scheduler the lists of a test in place of those of the store.
type configStore struct {
	store.Store
	monitors []domain.Monitor
	err      error
}

func (c *configStore) ListMonitors(context.Context) ([]domain.Monitor, error) {
	return c.monitors, c.err
}

func (c *configStore) GetEndpoint(ctx context.Context, id domain.EndpointID) (domain.Endpoint, error) {
	if c.err != nil {
		return domain.Endpoint{}, c.err
	}
	return c.Store.GetEndpoint(ctx, id)
}

// TestOutageKeepsTheTargetsReadLast stops the database before the first check of
// a monitor, and between an edit and the next check.
func TestOutageKeepsTheTargetsReadLast(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	cs := &configStore{Store: st, monitors: []domain.Monitor{addMonitor(t, st, "m1", nil)}}
	s.Store = cs
	sem := make(chan struct{}, s.Workers)
	check := func(want string) {
		t.Helper()
		before := p.calls()
		clk.Advance(10 * time.Second)
		tickOnce(s, sem)
		if n := p.calls() - before; n != 1 || p.lastSpec().Target != want {
			t.Fatalf("%d checks, the last one of %q; want one of %s", n, p.lastSpec().Target, want)
		}
	}
	tickOnce(s, sem)
	cs.err = errors.New("db gone")
	check("192.0.2.10:80")

	cs.err = nil
	if err := st.UpsertEndpoint(context.Background(), domain.Endpoint{ID: "e-m1", HostID: "h1", Target: "192.0.2.20:80"}); err != nil {
		t.Fatal(err)
	}
	tickOnce(s, sem)
	cs.err = errors.New("db gone")
	check("192.0.2.20:80")
}

// TestWorkerDoesNotWaitForADownDatabase has a write that hangs. The result of
// another monitor must be safe in the spool at once, and its worker must be free
// as soon as the database counts as down.
func TestWorkerDoesNotWaitForADownDatabase(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	s.recording <- struct{}{} // the write that hangs
	clk.Advance(10 * time.Second)
	s.tick(context.Background(), sem)
	for deadline := time.Now().Add(10 * time.Second); s.Spool.Pending() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the result is only in memory while the database hangs")
		}
	}
	replayed := make(chan int, 1)
	go func() { replayed <- s.replayPass(context.Background()) }()
	select {
	case n := <-replayed:
		if n != 0 {
			t.Errorf("a replay took %d results that a worker has in hand", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a replay waits to record a result that a worker has in hand")
	}

	s.setStoreDown(true)
	free := make(chan struct{})
	go func() { s.wg.Wait(); close(free) }()
	select {
	case <-free:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker still waits, although the database is down")
	}
	<-s.recording
	s.Replay(context.Background())
	if obs, err := st.ListObservations(context.Background(), "m1", 10); err != nil || len(obs) != 1 || s.DatabaseDown() {
		t.Fatalf("after the replay: %d results, %v, down %v", len(obs), err, s.DatabaseDown())
	}
}

func TestTickForgetsDeletedMonitors(t *testing.T) {
	s, _, st := newTestScheduler(t, 4, &fakeProbe{})
	m1, m2 := addMonitor(t, st, "m1", nil), addMonitor(t, st, "m2", nil)
	cs := &configStore{Store: st, monitors: []domain.Monitor{m1, m2}}
	s.Store = cs
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	cs.monitors = cs.monitors[1:]
	tickOnce(s, sem)
	if _, kept := s.marks["m2"]; len(s.marks) != 1 || !kept {
		t.Fatalf("marks = %v, want m2 only", s.marks)
	}
}

// TestChecksGoOnWhileTheDatabaseCannotBeRead also checks that the log says it
// once, not at every tick.
func TestChecksGoOnWhileTheDatabaseCannotBeRead(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	var log bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&log, nil))
	cs := &configStore{Store: st, monitors: []domain.Monitor{addMonitor(t, st, "m1", nil)}}
	s.Store = cs
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	if s.DatabaseDown() {
		t.Fatal("DatabaseDown before the first fault")
	}
	cs.err = errors.New("db gone")
	for range 3 {
		clk.Advance(10 * time.Second)
		tickOnce(s, sem)
	}
	if !s.DatabaseDown() {
		t.Fatal("DatabaseDown = false while no monitor can be read")
	}
	if p.calls() != 3 {
		t.Fatalf("checks while the database is gone = %d, want 3", p.calls())
	}
	cs.err = nil
	clk.Advance(10 * time.Second)
	tickOnce(s, sem)
	tickOnce(s, sem)
	if s.DatabaseDown() {
		t.Fatal("DatabaseDown after the last fault")
	}
	if strings.Count(log.String(), "db gone") != 1 || strings.Count(log.String(), "can be read again") != 1 {
		t.Fatalf("want one line for the error and one for its end:\n%s", &log)
	}
	if p.calls() != 4 {
		t.Fatalf("checks after the error = %d, want 4", p.calls())
	}
}

// TestTickLogsNoErrorAtShutdown cancels the context, as a stop in the middle of
// a pass does. The read then fails, and that is no fault of the database.
func TestTickLogsNoErrorAtShutdown(t *testing.T) {
	s, _, _ := newTestScheduler(t, 1)
	var log bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&log, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.tick(ctx, make(chan struct{}, 1))
	if log.Len() != 0 {
		t.Fatalf("a shutdown logged:\n%s", &log)
	}
}

// TestStopEndsACheckAtOnce stops while a target does not answer. The result is
// of no use, so the stop must not wait for it.
func TestStopEndsACheckAtOnce(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 1)}
	s, clk, st := newTestScheduler(t, 1, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, 1)
	s.tick(s.ctx, sem)
	clk.Advance(10 * time.Second)
	s.tick(s.ctx, sem)
	<-p.started
	stopped := make(chan struct{})
	go func() { s.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second): // the timeout of the check is 10 seconds
		t.Fatal("the stop waits for the check")
	}
	if obs, err := st.ListObservations(context.Background(), "m1", 10); err != nil || len(obs) != 0 {
		t.Fatalf("a stop is no result of the target: %+v %v", obs, err)
	}

	var log bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&log, nil))
	if _, err := s.RunOnce(context.Background(), "m1"); !errors.Is(err, errAborted) || log.Len() != 0 || p.calls() != 1 {
		t.Fatalf("check after the stop: err = %v, checks = %d, want errAborted and no log line:\n%s", err, p.calls(), &log)
	}
}

// TestCheckNowCountsWhenItsClientLeaves ends the request during the check. The
// check took the slot of the monitor, so its result must be stored.
func TestCheckNowCountsWhenItsClientLeaves(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 1)}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	ctx, leave := context.WithCancel(context.Background())
	answered := make(chan error, 1)
	go func() { _, err := s.RunOnce(ctx, "m1"); answered <- err }()
	<-p.started
	leave()
	if err := <-answered; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the end of the request", err)
	}
	close(p.block)
	s.wg.Wait()
	if obs, err := st.ListObservations(context.Background(), "m1", 10); err != nil || len(obs) != 1 || obs[0].Outcome != domain.OutcomeOK {
		t.Fatalf("stored: %+v %v, want the result", obs, err)
	}
}

// TestBadGroupDoesNotStopChecks puts two groups in a cycle, as only a direct
// change of the database can. Every monitor must keep running.
func TestBadGroupDoesNotStopChecks(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	var log bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&log, nil))
	ctx := context.Background()
	a, b := domain.GroupID("a"), domain.GroupID("b")
	putGroup := func(g domain.Group) {
		t.Helper()
		if err := st.UpsertGroup(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	putGroup(domain.Group{ID: a, Name: "a", ParentID: &b, IntervalNs: int64(30 * time.Second)})
	putGroup(domain.Group{ID: b, Name: "b", ParentID: &a})
	addMonitor(t, st, "good", nil)
	addMonitor(t, st, "in-cycle", func(m *domain.Monitor) { m.PrimaryGroup, m.IntervalNs = b, 0 })
	sem := make(chan struct{}, s.Workers)

	tickOnce(s, sem)
	clk.Advance(30 * time.Second)
	tickOnce(s, sem)
	if p.calls() != 2 {
		t.Fatalf("checks = %d, want 2", p.calls())
	}
	if _, err := s.RunOnce(ctx, "in-cycle"); err != nil {
		t.Fatalf("check now: %v", err)
	}
	if got := p.lastSpec().Interval; got != 30*time.Second {
		t.Fatalf("interval = %v, want the 30s of group a", got)
	}
	if got := s.Metrics.GroupProblems.Load(); got != 1 {
		t.Fatalf("group problems = %d, want 1", got)
	}

	putGroup(domain.Group{ID: b, Name: "b"})
	tickOnce(s, sem)
	tickOnce(s, sem)
	if got := s.Metrics.GroupProblems.Load(); got != 0 {
		t.Fatalf("group problems after the repair = %d, want 0", got)
	}
	if strings.Count(log.String(), "group problem; ") != 1 || strings.Count(log.String(), "group problem is gone") != 1 {
		t.Fatalf("want one line for the problem and one for its end:\n%s", &log)
	}
}

// BenchmarkTick is an idle pass over 1,000 monitors: it reads them from SQLite
// and starts no check. The daemon does this five times a second.
func BenchmarkTick(b *testing.B) {
	s, _, st := newTestScheduler(b, 64)
	for i := range 1000 {
		addMonitor(b, st, domain.MonitorID(domain.NewID()), func(m *domain.Monitor) {
			m.Name = fmt.Sprintf("monitor %d", i)
			m.Params = map[string]string{"expect_status": "200", "header": "Accept: text/html"}
			m.Tags = []string{"web"}
		})
	}
	sem := make(chan struct{}, s.Workers)
	b.ReportAllocs()
	for b.Loop() {
		s.tick(context.Background(), sem)
	}
}

func TestPhaseOffsetStableAndInRange(t *testing.T) {
	interval := time.Minute
	seen := map[int64]bool{}
	for _, id := range []domain.MonitorID{"a", "b", "c", "d", "e", "f"} {
		p := phaseOffset(id, interval)
		if p != phaseOffset(id, interval) {
			t.Fatalf("phase for %s not stable", id)
		}
		if p < 0 || p >= int64(interval) {
			t.Fatalf("phase %d out of range", p)
		}
		seen[p] = true
	}
	if len(seen) < 4 {
		t.Fatalf("phases bunch together: %v", seen)
	}
	// Zero interval falls back to the default.
	if currentSlot("a", t0, 0) != currentSlot("a", t0, domain.DefaultInterval) {
		t.Fatal("zero interval must use the default")
	}
	if currentSlot("a", time.Unix(0, 0), time.Minute) != 0 {
		t.Fatal("slot before the phase offset must be 0")
	}
}

func TestCheckDeadlineIsMinOfIntervalAndTimeout(t *testing.T) {
	cases := []struct {
		timeout, interval, want time.Duration
	}{
		{0, time.Minute, 10 * time.Second},
		{0, 10 * time.Second, 10 * time.Second},
		{5 * time.Second, time.Minute, 5 * time.Second},
		{30 * time.Second, 10 * time.Second, 10 * time.Second},
	}
	for _, c := range cases {
		p := &fakeProbe{}
		s, _, st := newTestScheduler(t, 4, p)
		addMonitor(t, st, "m1", func(m *domain.Monitor) {
			m.TimeoutNs = int64(c.timeout)
			m.IntervalNs = int64(c.interval)
		})
		if _, err := s.RunOnce(context.Background(), "m1"); err != nil {
			t.Fatal(err)
		}
		if got := p.lastSpec().Timeout; got != c.want {
			t.Errorf("timeout %v interval %v: deadline %v, want %v", c.timeout, c.interval, got, c.want)
		}
	}
}

func TestRunOnceStoresAndReturnsObservation(t *testing.T) {
	p := &fakeProbe{}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	obs, err := s.RunOnce(context.Background(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if obs.MonitorID != "m1" || obs.Outcome != domain.OutcomeOK || obs.ID == "" {
		t.Fatalf("obs = %+v", obs)
	}
	if obs.ScheduledAt != t0 {
		t.Fatalf("scheduled_at = %v, want the clock's %v", obs.ScheduledAt, t0)
	}
	spec := p.lastSpec()
	if spec.Target != "192.0.2.10:80" || spec.SpreadN != 1 || spec.IntervalSource != "monitor" {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestRunOnceErrorDoesNotReturnOldObservation(t *testing.T) {
	p := &fakeProbe{}
	s, _, st := newTestScheduler(t, 4, p)
	m := addMonitor(t, st, "m1", nil)
	ctx := context.Background()
	if _, err := s.RunOnce(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	m.EndpointID = "e-missing"
	if err := st.UpsertMonitor(ctx, m); err != nil {
		t.Fatal(err)
	}
	obs, err := s.RunOnce(ctx, "m1")
	if err == nil {
		t.Fatalf("want an error for a missing endpoint, got old observation %+v", obs)
	}
}

func TestRunOnceRefusesOverlap(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 2)}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, err := s.RunOnce(ctx, "m1")
		done <- err
	}()
	<-p.started
	if _, err := s.RunOnce(ctx, "m1"); !errors.Is(err, ErrRunning) {
		t.Fatalf("second RunOnce while the first runs: want ErrRunning, got %v", err)
	}
	close(p.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunOnceUnknownMonitorAndType(t *testing.T) {
	p := &fakeProbe{}
	s, _, st := newTestScheduler(t, 4, p)
	ctx := context.Background()
	if _, err := s.RunOnce(ctx, "nope"); err == nil {
		t.Fatal("want error for unknown monitor")
	}
	addMonitor(t, st, "m1", func(m *domain.Monitor) { m.Type = domain.CheckDNS })
	obs, err := s.RunOnce(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeError || obs.Message == "" {
		t.Fatalf("unsupported type: %+v", obs)
	}
}

func TestStateChangeCallback(t *testing.T) {
	p := &fakeProbe{outcome: domain.OutcomeFail}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", func(m *domain.Monitor) { m.FailThreshold = 3; m.RecoverThreshold = 2 })
	type change struct{ prev, next domain.CheckState }
	var got []change
	s.OnStateChange = func(_ context.Context, _ store.Store, _ domain.Monitor, c domain.StateChange) error {
		got = append(got, change{c.Prev, c.Next})
		return nil
	}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := s.RunOnce(ctx, "m1"); err != nil {
			t.Fatal(err)
		}
	}
	p.mu.Lock()
	p.outcome = domain.OutcomeOK
	p.mu.Unlock()
	for i := 0; i < 2; i++ {
		if _, err := s.RunOnce(ctx, "m1"); err != nil {
			t.Fatal(err)
		}
	}
	want := []change{{domain.StateUnknown, domain.StateDown}, {domain.StateDown, domain.StateHealthy}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("changes = %v, want %v", got, want)
	}
	as, err := st.GetAlertState(ctx, "m1")
	if err != nil || as.State != domain.StateHealthy {
		t.Fatalf("alert state = %+v err=%v", as, err)
	}
}

func TestSpreadShutdownMidProbeStoresNothing(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 4)}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", func(m *domain.Monitor) { m.SpreadN = 3 })
	done := make(chan error, 1)
	go func() {
		_, err := s.RunOnce(context.Background(), "m1")
		done <- err
	}()
	<-p.started
	s.Stop()
	if err := <-done; !errors.Is(err, errAborted) {
		t.Fatalf("err = %v, want errAborted", err)
	}
	obs, err := st.ListObservations(context.Background(), "m1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 0 {
		t.Fatalf("shutdown stored a false result: %+v", obs[0])
	}
}

func TestSpreadShutdownKeepsPartialWindow(t *testing.T) {
	p := &fakeProbe{started: make(chan struct{}, 4)}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", func(m *domain.Monitor) { m.SpreadN = 3 })
	done := make(chan error, 1)
	go func() {
		_, err := s.RunOnce(context.Background(), "m1")
		done <- err
	}()
	<-p.started // first probe done; the window waits for the second
	s.Stop()
	<-done
	obs, err := st.ListObservations(context.Background(), "m1", 10)
	if err != nil || len(obs) != 1 {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	o := obs[0]
	if o.Sent != 1 || o.OK != 1 || o.NeverAttempted != 2 {
		t.Fatalf("partial window: sent=%d ok=%d never=%d", o.Sent, o.OK, o.NeverAttempted)
	}
}

func TestStartStop(t *testing.T) {
	s, _, _ := newTestScheduler(t, 0, &fakeProbe{})
	if s.Workers != 64 {
		t.Fatalf("default workers = %d", s.Workers)
	}
	s.Start(context.Background())
	s.Stop()
	s.Stop() // a second stop is harmless
}

func TestNewDefaults(t *testing.T) {
	s := New(nil, nil, nil, nil, 0, nil)
	if s.Clock == nil || s.Log == nil || s.Workers != 64 {
		t.Fatalf("defaults not set: %+v", s)
	}
}
