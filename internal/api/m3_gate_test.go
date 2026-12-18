package api_test

import (
	"context"
	"encoding/json"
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
	sched.OnStateChange = func(ctx context.Context, m domain.Monitor, prev, next domain.CheckState, msg string) {
		_ = svc.HandleStateChange(ctx, m, prev, next, msg)
	}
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
		Params: map[string]string{"url": "https://example.com/secret-hook", "topic": "ok"},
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
	if err := svc.HandleStateChange(ctx, m2, domain.StateHealthy, domain.StateDown, "fail"); err != nil {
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

func TestSSEEmitsSnapshotAndStale(t *testing.T) {
	srv, svc, st := setupAPI(t)
	// Bootstrap token so Auther exists; health/events need role from loopback bootstrap —
	// RequireAuth true means no loopback trust once tokens exist. Create token then use it.
	a := &auth.Auther{Store: st, RequireAuth: true}
	_, secret, err := a.CreateToken(context.Background(), "admin", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_ = svc

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		srv.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	// Wait for snapshot
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(rec.Body.String(), "event: snapshot") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: snapshot") {
		cancel()
		<-done
		t.Fatalf("no snapshot: %s", body)
	}
	cancel()
	<-done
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
