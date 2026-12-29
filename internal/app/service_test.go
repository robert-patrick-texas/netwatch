package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/probe"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

func TestAddHTTPAndObserve(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sp, err := spool.Open(filepath.Join(dir, "spool"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()
	reg := probe.NewRegistry(probe.NewHTTPProbe())
	sched := schedule.New(st, sp, reg, clock.NewReal(), 4, nil)
	svc := &app.Service{Store: st, Spool: sp, Scheduler: sched}

	ctx := context.Background()
	root, err := svc.EnsureRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// child group with 10s interval inheritance
	child, err := svc.CreateGroup(ctx, "edge", root, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{
		Name: "fixture", Type: domain.CheckHTTP, Target: srv.URL, GroupID: child.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	obs, err := svc.CheckNow(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeOK {
		t.Fatalf("outcome=%s msg=%s", obs.Outcome, obs.Message)
	}
	rows, err := svc.ListStatus(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if rows[0].Interval != 10*time.Second || rows[0].IntervalSource != "group:"+string(child.ID) {
		t.Fatalf("inheritance %+v", rows[0])
	}
	if rows[0].State != domain.StateHealthy {
		t.Fatalf("state %s", rows[0].State)
	}
}

// TestBadGroupStopsNoReaderAndRefusesWrites puts two groups in a cycle, as only
// a direct change of the database can.
func TestBadGroupStopsNoReaderAndRefusesWrites(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	m := monitor(t, svc, "web")
	a, b := domain.GroupID("a"), domain.GroupID("b")
	for _, g := range []domain.Group{{ID: a, Name: "a", ParentID: &b}, {ID: b, Name: "b", ParentID: &a}} {
		if err := st.UpsertGroup(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := svc.ListStatus(ctx)
	if err != nil || len(rows) != 1 || rows[0].Interval != domain.DefaultInterval {
		t.Fatalf("status: rows=%+v err=%v", rows, err)
	}
	if _, err := svc.Availability(ctx, m.ID, t0, t0.Add(time.Hour)); err != nil {
		t.Fatalf("availability: %v", err)
	}
	if _, err := svc.CreateGroup(ctx, "c", a, 0); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("a write must name the cycle and refuse: %v", err)
	}
}
