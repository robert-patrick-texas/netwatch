package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netwatch/internal/api"
	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/probe"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

func setupAPI(t *testing.T) (*api.Server, *app.Service, *store.SQLite) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sp, err := spool.Open(filepath.Join(dir, "spool"), &spool.Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sp.Close() })
	reg := probe.NewRegistry(probe.NewHTTPProbe())
	sched := schedule.New(st, sp, reg, clock.NewReal(), 4, nil)
	svc := &app.Service{Store: st, Spool: sp, Scheduler: sched, RequireAuth: true}
	sched.OnStateChange = svc.HandleStateChange
	_, _ = svc.EnsureRoot(context.Background())
	return api.New(svc), svc, st
}

func TestPublicHTMLEscapesXSS(t *testing.T) {
	srv, svc, _ := setupAPI(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{
		Name: `<img src=x onerror=alert(1)>`, Type: domain.CheckHTTP, Target: "http://127.0.0.1:9/",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.UpsertStatusPage(ctx, domain.StatusPage{
		Slug: "xss", Title: `<script>alert(1)</script>`, Public: true,
		Branding: `<img src=x onerror=1>`, IncidentNote: `<b>note</b>`,
		MonitorIDs: []domain.MonitorID{m.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/status/xss", nil)
	srv.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "<script>") || strings.Contains(body, "<img ") {
		t.Fatalf("unescaped XSS tag: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") || !strings.Contains(body, "&lt;img") {
		t.Fatalf("expected escaped markup: %s", body)
	}
}

func TestNotifyURLRedacted(t *testing.T) {
	_, svc, _ := setupAPI(t)
	ch, err := svc.UpsertNotifyChannel(context.Background(), domain.NotifyChannel{
		Name: "hook", Type: "webhook",
		Params:  map[string]string{"url": "https://example.com/secret-hook", "topic": "ok"},
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Params["url"] != "***" {
		t.Fatalf("url not redacted: %v", ch.Params)
	}
	if ch.Params["topic"] != "ok" {
		t.Fatalf("topic should remain: %v", ch.Params)
	}
}

func TestMaintenanceSuppressesIncidents(t *testing.T) {
	_, svc, st := setupAPI(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "http://127.0.0.1:9/"})
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(time.Hour)
	if err := st.SetMaintenance(ctx, m.ID, &until); err != nil {
		t.Fatal(err)
	}
	m2, _ := st.GetMonitor(ctx, m.ID)
	if err := svc.HandleStateChange(ctx, svc.Store, m2, domain.StateChange{Prev: domain.StateHealthy, Next: domain.StateDown, Message: "fail", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	open, err := st.ListOpenIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 0 {
		t.Fatalf("expected no incidents under maintenance, got %+v", open)
	}
}

func TestMaintenanceAllowsResolve(t *testing.T) {
	_, svc, st := setupAPI(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "http://127.0.0.1:9/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleStateChange(ctx, svc.Store, m, domain.StateChange{Prev: domain.StateHealthy, Next: domain.StateDown, Message: "fail", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	open, err := st.ListOpenIncidents(ctx)
	if err != nil || len(open) != 1 {
		t.Fatalf("expected 1 open incident: %v %+v", err, open)
	}
	until := time.Now().UTC().Add(time.Hour)
	if err := st.SetMaintenance(ctx, m.ID, &until); err != nil {
		t.Fatal(err)
	}
	m2, _ := st.GetMonitor(ctx, m.ID)
	if err := svc.HandleStateChange(ctx, svc.Store, m2, domain.StateChange{Prev: domain.StateDown, Next: domain.StateHealthy, Message: "ok", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	open, err = st.ListOpenIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 0 {
		t.Fatalf("recovery under maintenance must resolve incidents, got %+v", open)
	}
}

func readSSEEvents(t *testing.T, r io.Reader, want int, timeout time.Duration) []string {
	t.Helper()
	ch := make(chan string, 32)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		var cur string
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				cur = strings.TrimPrefix(line, "event: ")
			}
			if line == "" && cur != "" {
				ch <- cur
				cur = ""
			}
		}
	}()
	var events []string
	deadline := time.After(timeout)
	for len(events) < want {
		select {
		case e, ok := <-ch:
			if !ok {
				return events
			}
			events = append(events, e)
		case <-deadline:
			return events
		}
	}
	return events
}

func TestSSEEmitsSnapshotAndStale(t *testing.T) {
	srv, svc, st := setupAPI(t)
	srv.SSEInterval = 20 * time.Millisecond
	a := &auth.Auther{Store: st, RequireAuth: true}
	_, secret, err := a.CreateToken(context.Background(), "admin", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{
		Name: "stall", Type: domain.CheckHTTP, Target: "http://127.0.0.1:9/",
		Interval: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Observation older than 2× interval → collector stall once SSE ticks.
	old := time.Now().UTC().Add(-45 * time.Second)
	if err := st.ApplyObservation(ctx, domain.Observation{
		ID: domain.ObservationID(domain.NewID()), MonitorID: m.ID,
		StartedAt: old.Add(-time.Millisecond), FinishedAt: old,
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1,
	}); err != nil {
		t.Fatal(err)
	}

	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, hs.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}

	events := readSSEEvents(t, resp.Body, 3, 8*time.Second)
	cancel()
	if len(events) == 0 || events[0] != "snapshot" {
		t.Fatalf("expected snapshot first, got %v", events)
	}
	sawStale := false
	for _, e := range events {
		if e == "stale" {
			sawStale = true
			break
		}
	}
	if !sawStale {
		t.Fatalf("expected stale event for stalled collector, got %v", events)
	}
}

func TestSSEHealthyNotStale(t *testing.T) {
	srv, svc, st := setupAPI(t)
	srv.SSEInterval = 20 * time.Millisecond
	a := &auth.Auther{Store: st, RequireAuth: true}
	_, secret, err := a.CreateToken(context.Background(), "admin", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{
		Name: "ok", Type: domain.CheckHTTP, Target: "http://127.0.0.1:9/",
		Interval: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.ApplyObservation(ctx, domain.Observation{
		ID: domain.ObservationID(domain.NewID()), MonitorID: m.ID,
		StartedAt: now.Add(-time.Millisecond), FinishedAt: now,
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1,
	}); err != nil {
		t.Fatal(err)
	}

	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, hs.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Read past one SSE tick without seeing stale.
	events := readSSEEvents(t, resp.Body, 2, 5*time.Second)
	cancel()
	for _, e := range events {
		if e == "stale" {
			t.Fatalf("healthy 1m monitor must not emit stale within 5s: %v", events)
		}
	}
	if len(events) == 0 || events[0] != "snapshot" {
		t.Fatalf("expected snapshot, got %v", events)
	}
	sawUpdate := false
	for _, e := range events {
		if e == "update" {
			sawUpdate = true
		}
	}
	if !sawUpdate {
		t.Fatalf("expected update tick proving stream advanced without stale: %v", events)
	}
}

func TestHealthNoAuth(t *testing.T) {
	srv, _, st := setupAPI(t)
	a := &auth.Auther{Store: st, RequireAuth: true}
	_, _, _ = a.CreateToken(context.Background(), "a", domain.RoleAdmin)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("health should be public: %d %s", rec.Code, rec.Body.String())
	}
	var h map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&h)
	if h["ok"] != true {
		t.Fatalf("%v", h)
	}
}
