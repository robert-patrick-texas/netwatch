package app_test

import (
	"context"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/store"
)

// availSetup gives a service and a store on one fake clock, at t0, and a
// monitor with a 1m interval.
func availSetup(t *testing.T) (*app.Service, *store.SQLite, *clock.Fake, domain.Monitor) {
	t.Helper()
	svc, st := setupSvc(t)
	clk := clock.NewFake(t0)
	svc.Clock, st.Clock = clk, clk
	return svc, st, clk, monitor(t, svc, "web")
}

func observe(t *testing.T, st *store.SQLite, id domain.MonitorID, at time.Time, o domain.Observation) {
	t.Helper()
	o.ID, o.MonitorID, o.FinishedAt = domain.ObservationID(domain.NewID()), id, at
	if _, err := st.ApplyObservation(context.Background(), o); err != nil {
		t.Fatal(err)
	}
}

func wantReport(t *testing.T, svc *app.Service, id domain.MonitorID, from, to time.Time, up, down, excluded, unknown time.Duration) {
	t.Helper()
	rep, err := svc.Availability(context.Background(), id, from, to)
	if err != nil {
		t.Fatal(err)
	}
	got := [4]time.Duration{time.Duration(rep.UpNs), time.Duration(rep.DownNs), time.Duration(rep.ExcludedNs), time.Duration(rep.UnknownNs)}
	if want := [4]time.Duration{up, down, excluded, unknown}; got != want {
		t.Errorf("up, down, excluded, unknown = %v, want %v", got, want)
	}
}

// weekStore has a check every 10 s, without the time to write 60,480 rows.
type weekStore struct{ *store.SQLite }

func (weekStore) ListObservationsBetween(_ context.Context, id domain.MonitorID, from, to time.Time) (out []domain.Observation, _ error) {
	for at := from; at.Before(to); at = at.Add(10 * time.Second) {
		out = append(out, domain.Observation{MonitorID: id, FinishedAt: at, Outcome: domain.OutcomeOK})
	}
	return out, nil
}

// A report counts every check of its window: 0.1.0 stopped at 10,000.
func TestAvailabilityCoversAWeekAtTenSeconds(t *testing.T) {
	svc, st, clk, m := availSetup(t)
	m.IntervalNs = int64(10 * time.Second)
	if err := st.UpsertMonitor(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	svc.Store = weekStore{st}
	const week = 7 * 24 * time.Hour
	clk.Advance(week)
	wantReport(t, svc, m.ID, t0, t0.Add(week), week, 0, 0, 0)
}

// The checks before the window give the state at its start. A collector error
// says nothing about the target.
func TestAvailabilityStateAtTheStart(t *testing.T) {
	svc, st, clk, m := availSetup(t)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	for _, sec := range []int{-210, -150, -90} {
		observe(t, st, m.ID, at(sec), domain.Observation{Outcome: domain.OutcomeFail})
	}
	observe(t, st, m.ID, at(-30), domain.Observation{Outcome: domain.OutcomeOK})
	observe(t, st, m.ID, at(-20), domain.Observation{Outcome: domain.OutcomeError, CollectorSelf: true})
	observe(t, st, m.ID, at(20), domain.Observation{Outcome: domain.OutcomeError, CollectorSelf: true})
	observe(t, st, m.ID, at(30), domain.Observation{Outcome: domain.OutcomeOK})
	clk.Advance(time.Minute)
	wantReport(t, svc, m.ID, t0, at(60), 30*time.Second, 30*time.Second, 0, 0)
}

// The report reads back past the first 100 checks when they do not settle the
// state. A down monitor stays down while its checks are degraded, and a
// collector error says nothing.
func TestAvailabilityReadsBackUntilTheStateIsSure(t *testing.T) {
	for name, o := range map[string]domain.Observation{
		"degraded":         {Outcome: domain.OutcomeDegraded},
		"collector errors": {Outcome: domain.OutcomeError, CollectorSelf: true},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st, clk, m := availSetup(t)
			at := t0.Add(-3 * time.Hour)
			for range 3 {
				observe(t, st, m.ID, at, domain.Observation{Outcome: domain.OutcomeFail})
				at = at.Add(time.Minute)
			}
			for ; at.Before(t0); at = at.Add(time.Minute) {
				observe(t, st, m.ID, at, o)
			}
			observe(t, st, m.ID, t0, domain.Observation{Outcome: domain.OutcomeOK})
			observe(t, st, m.ID, t0.Add(time.Minute), domain.Observation{Outcome: domain.OutcomeOK})
			clk.Advance(2 * time.Minute)
			wantReport(t, svc, m.ID, t0, t0.Add(2*time.Minute), time.Minute, time.Minute, 0, 0)
		})
	}
}

// A retention run leaves what a 7-day report needs, also the checks just
// before its window.
func TestAvailabilityOfAWeekAfterRetention(t *testing.T) {
	svc, st, clk, m := availSetup(t)
	ctx := context.Background()
	m.IntervalNs = int64(15 * time.Minute)
	if err := st.UpsertMonitor(ctx, m); err != nil {
		t.Fatal(err)
	}
	const week = 7 * 24 * time.Hour
	for at := t0.Add(-50 * time.Minute); at.Before(t0.Add(week)); at = at.Add(15 * time.Minute) {
		observe(t, st, m.ID, at, domain.Observation{Outcome: domain.OutcomeFail})
	}
	clk.Advance(week)
	if err := st.PurgeRetention(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	wantReport(t, svc, m.ID, t0, t0.Add(week), 0, week, 0, 0)
}

// Every past pause and maintenance window stays excluded, and an edit of the
// monitor does not move them.
func TestAvailabilityKeepsPauseAndMaintenanceHistory(t *testing.T) {
	svc, st, clk, m := availSetup(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// One step for each minute from t0.
	steps := map[int]func(){
		2:  func() { must(st.SetPaused(ctx, m.ID, true)) },
		5:  func() { must(st.SetPaused(ctx, m.ID, false)) },
		7:  func() { until := t0.Add(10 * time.Minute); must(st.SetMaintenance(ctx, m.ID, &until)) },
		8:  func() { must(st.SetMaintenance(ctx, m.ID, nil)) }, // ends early
		10: func() { until := t0.Add(12 * time.Minute); must(st.SetMaintenance(ctx, m.ID, &until)) },
		11: func() { must(st.SetPaused(ctx, m.ID, true)) }, // over the maintenance
		13: func() { must(st.SetPaused(ctx, m.ID, false)) },
		14: func() {
			got, err := st.GetMonitor(ctx, m.ID)
			must(err)
			ep, err := st.GetEndpoint(ctx, m.EndpointID)
			must(err)
			got.Name = "web 2"
			must(st.UpdateMonitor(ctx, got, ep))
		},
	}
	for minute := range 16 {
		if do := steps[minute]; do != nil {
			do()
		}
		if got, err := st.GetMonitor(ctx, m.ID); err != nil {
			t.Fatal(err)
		} else if !got.Paused {
			observe(t, st, m.ID, clk.Now(), domain.Observation{Outcome: domain.OutcomeOK})
		}
		clk.Advance(time.Minute)
	}
	// Excluded: minutes 2-5, 7-8, 10-13.
	wantReport(t, svc, m.ID, t0, t0.Add(16*time.Minute), 9*time.Minute, 0, 7*time.Minute, 0)
	// Paused now, and the report still shows the time before.
	must(st.SetPaused(ctx, m.ID, true))
	clk.Advance(time.Minute)
	wantReport(t, svc, m.ID, t0.Add(13*time.Minute), t0.Add(20*time.Minute), 3*time.Minute, 0, time.Minute, 3*time.Minute)
}
