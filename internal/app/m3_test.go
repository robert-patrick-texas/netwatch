package app_test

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

func setupSvc(t *testing.T) (*app.Service, *store.SQLite) {
	t.Helper()
	return setupSvcIn(t, t.TempDir())
}

// setupSvcIn keeps the database in dir/t.db.
func setupSvcIn(t *testing.T, dir string) (*app.Service, *store.SQLite) {
	t.Helper()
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
	reg := probe.NewRegistry(probe.NewHTTPProbe(), probe.NewTLSProbe(), probe.NewDNSProbe(), probe.NewSSHProbe())
	sched := schedule.New(st, sp, reg, clock.NewReal(), 4, nil)
	svc := &app.Service{Store: st, Spool: sp, Scheduler: sched, RequireAuth: true}
	sched.OnStateChange = svc.HandleStateChange
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	return svc, st
}

func TestPublicStatusIsolation(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{
		Name: "secret-target", Type: domain.CheckHTTP, Target: "http://127.0.0.1:9/internal",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.UpsertStatusPage(ctx, domain.StatusPage{
		Slug: "pub", Title: "Public", Public: true, MonitorIDs: []domain.MonitorID{m.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.UpsertStatusPage(ctx, domain.StatusPage{
		Slug: "priv", Title: "Private", Public: false, MonitorIDs: []domain.MonitorID{m.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	pub, err := svc.PublicStatusPage(ctx, "pub")
	if err != nil {
		t.Fatal(err)
	}
	if len(pub.Monitors) != 1 || pub.Monitors[0].Name != "secret-target" {
		t.Fatalf("%+v", pub)
	}
	// Must not leak target
	b, _ := json.Marshal(pub)
	if strings.Contains(string(b), "127.0.0.1") || strings.Contains(string(b), string(m.ID)) {
		t.Fatalf("leaked internals: %s", b)
	}

	if _, err := svc.PublicStatusPage(ctx, "priv"); err == nil {
		t.Fatal("private page must not be public")
	}

	srv := api.New(svc)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/public/status/pub", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "127.0.0.1") {
		t.Fatal("target leaked via public API")
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/public/status/priv", nil)
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != 404 {
		t.Fatalf("private via public API: %d", rec2.Code)
	}
}

func TestAuthorizationRoles(t *testing.T) {
	svc, st := setupSvc(t)
	a := &auth.Auther{Store: st, RequireAuth: true}
	_, viewerSecret, err := a.CreateToken(context.Background(), "v", domain.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(svc)
	h := srv.Handler()

	body := strings.NewReader(`{"name":"x","type":"http","target":"http://127.0.0.1/"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/monitors", body)
	req.Header.Set("Authorization", "Bearer "+viewerSecret)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("viewer write code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestMaintenanceExpiry(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckTCP, Target: "127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	if err := st.SetMaintenance(ctx, m.ID, &past); err != nil {
		t.Fatal(err)
	}
	ids, err := svc.ExpireMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != m.ID {
		t.Fatalf("%v", ids)
	}
	got, _ := st.GetMonitor(ctx, m.ID)
	if got.MaintenanceUntil != nil {
		t.Fatalf("still set: %v", got.MaintenanceUntil)
	}
}
