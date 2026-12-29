package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
)

// TestPublicPageShowsEachState checks that each state has its own mark and word,
// and that only a healthy monitor gets the healthy mark.
func TestPublicPageShowsEachState(t *testing.T) {
	c, _, svc, st := adminClient(t)
	ctx := context.Background()
	now := time.Now().UTC()
	var ids []domain.MonitorID
	add := func(name string, state domain.CheckState, at time.Time) domain.MonitorID {
		t.Helper()
		m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: name, Type: domain.CheckHTTP, Target: "http://192.0.2.1/"})
		if err != nil {
			t.Fatal(err)
		}
		if state != "" {
			if err := st.PutAlertState(ctx, domain.AlertState{MonitorID: m.ID, State: state, LastAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, m.ID)
		return m.ID
	}
	add("a-healthy", domain.StateHealthy, now)
	add("a-degraded", domain.StateDegraded, now)
	add("a-down", domain.StateDown, now)
	add("a-stale", domain.StateHealthy, now.Add(-time.Hour))
	add("a-new", "", now)
	if err := svc.Pause(ctx, add("a-paused", domain.StateHealthy, now)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpsertStatusPage(ctx, domain.StatusPage{Slug: "ops", Title: "Ops", Public: true, MonitorIDs: ids}); err != nil {
		t.Fatal(err)
	}

	rec := do(c.h, route{method: "GET", path: "/status/ops"}, nil)
	page := rec.Body.String()
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" || !strings.HasPrefix(page, "<!DOCTYPE html>") {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("Content-Type"), page)
	}
	for _, want := range []string{
		`<span class="ok">●</span> a-healthy: healthy<`,
		`<span class="deg">◐</span> a-degraded: degraded<`,
		`<span class="down">■</span> a-down: down<`,
		`<span>◇</span> a-stale: stale<`,
		`<span>○</span> a-new: unknown<`,
		`<span>○</span> a-paused: unknown<`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	if strings.Count(page, "●") != 1 {
		t.Error("a monitor that is not healthy has the healthy mark")
	}
	if strings.Contains(page, "<script") {
		t.Error("the page has a script")
	}
	if t.Failed() {
		t.Log(page)
	}

	// The JSON says the same, and a trailing slash still finds the page.
	if out := c.want(200, "GET", "/api/v1/public/status/ops/", ""); !strings.Contains(out, `{"name":"a-paused","state":"unknown"}`) {
		t.Errorf("public JSON: %s", out)
	}
	c.want(200, "GET", "/status/ops/", "")

	// The page shares its rows with other readers, but a change shows at once.
	for i, id := range ids[:3] {
		c.want(200, "POST", "/api/v1/monitors/"+string(id)+"/pause", "")
		if out := c.want(200, "GET", "/api/v1/public/status/ops", ""); strings.Count(out, `"unknown"`) != 3+i {
			t.Errorf("after pause %d: %s", i+1, out)
		}
	}
}

// TestPublicPageHidesStoreErrors checks that a store failure is not "not found",
// and that its cause does not reach a public reader.
func TestPublicPageHidesStoreErrors(t *testing.T) {
	c, _, _, st := adminClient(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/status/ops", "/api/v1/public/status/ops"} {
		if msg := wantError(t, path, do(c.h, route{method: "GET", path: path}, nil), 500); msg != "the status page is not available" {
			t.Errorf("%s: %q", path, msg)
		}
	}
}
