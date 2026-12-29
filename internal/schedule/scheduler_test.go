package schedule

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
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

func newTestScheduler(t *testing.T, workers int, probes ...probe.Probe) (*Scheduler, *clock.Fake, *store.SQLite) {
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

func addMonitor(t *testing.T, st store.Store, id domain.MonitorID, edit func(*domain.Monitor)) domain.Monitor {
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

func TestTickRecordsScheduleLag(t *testing.T) {
	p := &fakeProbe{}
	s, clk, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	sem := make(chan struct{}, s.Workers)
	tickOnce(s, sem)
	next := currentSlot("m1", clk.Now(), 10*time.Second) + 1
	clk.Set(slotStart("m1", next, 10*time.Second).Add(3 * time.Second))
	tickOnce(s, sem)
	if got := time.Duration(s.Metrics.ScheduleLagNs.Load()); got != 3*time.Second {
		t.Fatalf("lag = %v, want 3s", got)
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
	s.OnStateChange = func(_ context.Context, _ domain.Monitor, prev, next domain.CheckState, _ string) {
		got = append(got, change{prev, next})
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

// alertStateErrStore fails alert state reads or writes; the rest goes to the real store.
type alertStateErrStore struct {
	store.Store
	getErr, putErr error
}

func (a alertStateErrStore) GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error) {
	if a.getErr != nil {
		return domain.AlertState{}, a.getErr
	}
	return a.Store.GetAlertState(ctx, id)
}

func (a alertStateErrStore) PutAlertState(ctx context.Context, s domain.AlertState) error {
	if a.putErr != nil {
		return a.putErr
	}
	return a.Store.PutAlertState(ctx, s)
}

func TestAlertStateReadErrorIsNotAFalseRecovery(t *testing.T) {
	p := &fakeProbe{}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", nil)
	ctx := context.Background()
	down := domain.AlertState{MonitorID: "m1", State: domain.StateDown, ConsecutiveFail: 5, LastAt: t0}
	if err := st.PutAlertState(ctx, down); err != nil {
		t.Fatal(err)
	}
	s.Store = alertStateErrStore{Store: st, getErr: errors.New("db busy")}
	called := false
	s.OnStateChange = func(context.Context, domain.Monitor, domain.CheckState, domain.CheckState, string) { called = true }
	if _, err := s.RunOnce(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("one OK after a failed state read reported a state change")
	}
	got, err := st.GetAlertState(ctx, "m1")
	if err != nil || got.State != domain.StateDown {
		t.Fatalf("stored state = %+v err=%v, want down", got, err)
	}
	// A failed write is logged; the check still returns its observation.
	s.Store = alertStateErrStore{Store: st, putErr: errors.New("disk full")}
	if obs, err := s.RunOnce(ctx, "m1"); err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestSpreadShutdownMidProbeStoresNothing(t *testing.T) {
	p := &fakeProbe{block: make(chan struct{}), started: make(chan struct{}, 4)}
	s, _, st := newTestScheduler(t, 4, p)
	addMonitor(t, st, "m1", func(m *domain.Monitor) { m.SpreadN = 3 })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := s.RunOnce(ctx, "m1")
		done <- err
	}()
	<-p.started
	cancel()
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := s.RunOnce(ctx, "m1")
		done <- err
	}()
	<-p.started // first probe done; the window waits for the second
	cancel()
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
