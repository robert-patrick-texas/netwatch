package app_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/clock"
	"netwatch/internal/config"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
	"netwatch/internal/store"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func hookServer(t *testing.T, status int) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var hits atomic.Int32
	var last atomic.Value
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last.Store(string(b))
		hits.Add(1)
		w.WriteHeader(status)
	}))
	t.Cleanup(hs.Close)
	return hs, &hits, &last
}

func reg() *notify.Registry { return notify.NewRegistry(notify.NewWebhook()) }

func monitor(t *testing.T, svc *app.Service, name string) domain.Monitor {
	t.Helper()
	m, err := svc.AddMonitor(context.Background(), app.AddMonitorRequest{Name: name, Type: domain.CheckHTTP, Target: "http://192.0.2.1/"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func due(t *testing.T, st *store.SQLite, at time.Time) []domain.NotifyOutboxItem {
	t.Helper()
	items, err := st.ListDueOutbox(context.Background(), at, 50)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestOutboxRetriesThenDeadLetters(t *testing.T) {
	svc, st := setupSvc(t)
	clk := clock.NewFake(t0)
	svc.Clock = clk
	ctx := context.Background()
	hs, hits, _ := hookServer(t, 500)
	if _, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "h", Type: "webhook", Enabled: true, Params: map[string]string{"url": hs.URL}}); err != nil {
		t.Fatal(err)
	}
	m := monitor(t, svc, "web")
	if err := svc.HandleStateChange(ctx, m, domain.StateHealthy, domain.StateDown, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DrainOutbox(ctx, reg()); err != nil {
		t.Fatal(err)
	}
	// First retry waits one minute.
	if n := len(due(t, st, t0.Add(59*time.Second))); n != 0 {
		t.Fatalf("retry before backoff: %d due", n)
	}
	items := due(t, st, t0.Add(61*time.Second))
	if len(items) != 1 || items[0].Attempts != 1 || !strings.Contains(items[0].LastError, "500") {
		t.Fatalf("after 1 failure: %+v", items)
	}
	for i := 2; i <= app.MaxOutboxAttempts; i++ {
		clk.Advance(2 * time.Hour)
		if err := svc.DrainOutbox(ctx, reg()); err != nil {
			t.Fatal(err)
		}
		if i == app.MaxOutboxAttempts-1 {
			if items := due(t, st, t0.Add(1000*time.Hour)); len(items) != 1 || items[0].Attempts != i {
				t.Fatalf("after %d failures: %+v", i, items)
			}
		}
	}
	if got := hits.Load(); got != app.MaxOutboxAttempts {
		t.Fatalf("want %d attempts, got %d", app.MaxOutboxAttempts, got)
	}
	if items := due(t, st, t0.Add(1000*time.Hour)); len(items) != 0 {
		t.Fatalf("dead letter must leave the queue: %+v", items)
	}
	clk.Advance(2 * time.Hour)
	_ = svc.DrainOutbox(ctx, reg())
	if got := hits.Load(); got != app.MaxOutboxAttempts {
		t.Fatalf("dead letter retried: %d", got)
	}
}

func TestOutboxDeliversOnce(t *testing.T) {
	svc, st := setupSvc(t)
	svc.Clock = clock.NewFake(t0)
	ctx := context.Background()
	hs, hits, last := hookServer(t, 204)
	if _, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "h", Type: "webhook", Enabled: true, Params: map[string]string{"url": hs.URL}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "off", Type: "webhook", Enabled: false, Params: map[string]string{"url": hs.URL}}); err != nil {
		t.Fatal(err)
	}
	m := monitor(t, svc, "web")
	if err := svc.HandleStateChange(ctx, m, domain.StateHealthy, domain.StateDown, "boom"); err != nil {
		t.Fatal(err)
	}
	if n := len(due(t, st, t0)); n != 1 {
		t.Fatalf("a disabled channel gets nothing: want 1 item, got %d", n)
	}
	for i := 0; i < 2; i++ {
		if err := svc.DrainOutbox(ctx, reg()); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 || !strings.Contains(last.Load().(string), `"monitor_name":"web"`) {
		t.Fatalf("hits=%d body=%v", hits.Load(), last.Load())
	}
	if err := svc.DrainOutbox(ctx, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOutboxBadChannel(t *testing.T) {
	svc, st := setupSvc(t)
	svc.Clock = clock.NewFake(t0)
	ctx := context.Background()
	ch, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "p", Type: "pager", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	m := monitor(t, svc, "web")
	if err := svc.HandleStateChange(ctx, m, domain.StateHealthy, domain.StateDown, "x"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DrainOutbox(ctx, reg()); err != nil {
		t.Fatal(err)
	}
	items := due(t, st, t0.Add(time.Hour))
	if len(items) != 1 || !strings.Contains(items[0].LastError, "unknown notifier") {
		t.Fatalf("%+v", items)
	}
	ch.Enabled = false
	ch.Params = nil
	if _, err := svc.UpsertNotifyChannel(ctx, ch); err != nil {
		t.Fatal(err)
	}
	svc.Clock.(*clock.Fake).Advance(time.Hour)
	if err := svc.DrainOutbox(ctx, reg()); err != nil {
		t.Fatal(err)
	}
	items = due(t, st, t0.Add(10*time.Hour))
	if len(items) != 1 || items[0].LastError != "channel missing/disabled" {
		t.Fatalf("%+v", items)
	}
}

func TestNoNotificationWhilePausedOrInMaintenance(t *testing.T) {
	svc, st := setupSvc(t)
	clk := clock.NewFake(t0)
	svc.Clock = clk
	ctx := context.Background()
	if _, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "h", Type: "webhook", Enabled: true, Params: map[string]string{"url": "http://127.0.0.1:9/"}}); err != nil {
		t.Fatal(err)
	}
	m := monitor(t, svc, "web")
	paused := m
	paused.Paused = true
	until := t0.Add(time.Hour)
	maint := m
	maint.MaintenanceUntil = &until
	expired := t0.Add(-time.Minute)
	pastMaint := m
	pastMaint.MaintenanceUntil = &expired

	for name, mon := range map[string]domain.Monitor{"paused": paused, "maintenance": maint} {
		if err := svc.HandleStateChange(ctx, mon, domain.StateHealthy, domain.StateDown, "x"); err != nil {
			t.Fatal(err)
		}
		if n := len(due(t, st, t0.Add(time.Hour))); n != 0 {
			t.Fatalf("%s: %d notifications", name, n)
		}
	}
	if err := svc.HandleStateChange(ctx, m, domain.StateDown, domain.StateDown, "x"); err != nil {
		t.Fatal(err)
	}
	if n := len(due(t, st, t0.Add(time.Hour))); n != 0 {
		t.Fatalf("no state change, yet %d notifications", n)
	}
	if err := svc.HandleStateChange(ctx, pastMaint, domain.StateHealthy, domain.StateDown, "x"); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleStateChange(ctx, m, domain.StateDown, domain.StateDegraded, "x"); err != nil {
		t.Fatal(err)
	}
	if n := len(due(t, st, t0.Add(time.Hour))); n != 1 {
		t.Fatalf("expired maintenance: want 1 open notification, got %d", n)
	}
	if err := svc.HandleStateChange(ctx, m, domain.StateDegraded, domain.StateHealthy, "ok"); err != nil {
		t.Fatal(err)
	}
	items := due(t, st, t0.Add(time.Hour))
	if len(items) != 2 || !strings.Contains(items[0].Payload+items[1].Payload, `"event":"resolve"`) {
		t.Fatalf("resolve not sent: %+v", items)
	}
	incs, err := svc.ListIncidents(ctx, m.ID, 10)
	if err != nil || len(incs) != 1 || incs[0].ResolvedAt == nil {
		t.Fatalf("incidents: %+v %v", incs, err)
	}
	if err := svc.HandleStateChange(ctx, m, domain.StateDown, domain.StateHealthy, "no open incident"); err != nil {
		t.Fatal(err)
	}
}

func TestNotifyChannelSecretsKept(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	ch, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "n", Type: "ntfy", Enabled: true,
		Params: map[string]string{"topic": "t", "token": "s3cret"}})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Params["token"] != "***" {
		t.Fatalf("not redacted: %v", ch.Params)
	}
	list, err := svc.ListNotifyChannels(ctx)
	if err != nil || len(list) != 1 || list[0].Params["token"] != "***" {
		t.Fatalf("list: %+v %v", list, err)
	}
	list[0].Params["topic"] = "t2"
	if _, err := svc.UpsertNotifyChannel(ctx, list[0]); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetNotifyChannel(ctx, ch.ID)
	if err != nil || got.Params["token"] != "s3cret" || got.Params["topic"] != "t2" {
		t.Fatalf("stored: %+v %v", got.Params, err)
	}
	if !got.CreatedAt.Equal(ch.CreatedAt) {
		t.Fatalf("created_at changed: %v -> %v", ch.CreatedAt, got.CreatedAt)
	}
}

func TestImportConfig(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	monitor(t, svc, "existing")
	doc := config.ImportDoc{
		Groups: []config.ImportGroup{
			{Name: "root"},
			{Name: "edge", Interval: "30s"},
			{Name: "edge-child", Parent: "edge"},
			{Name: "lost", Parent: "nowhere"},
			{Name: "badiv", Interval: "often"},
			{Name: "gone", Delete: true},
		},
		Monitors: []config.ImportMonitor{
			{Name: "existing", Type: domain.CheckHTTP, Target: "http://192.0.2.1/"},
			{Name: "new", Type: domain.CheckHTTP, Target: "http://192.0.2.9/", Group: "edge", Interval: "1m"},
			{Name: "badiv", Type: domain.CheckHTTP, Target: "http://192.0.2.9/", Interval: "often"},
			{Name: "badtype", Type: "gopher", Target: "x"},
			{Name: "old", Type: domain.CheckHTTP, Target: "x", Delete: true},
		},
	}
	preview := doc
	preview.Preview = true
	res, err := svc.ImportConfig(ctx, preview)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := svc.ListStatus(ctx)
	if len(rows) != 1 {
		t.Fatalf("preview changed the store: %d rows", len(rows))
	}
	actions := func(rs []config.RowResult) map[string]string {
		out := map[string]string{}
		for _, r := range rs {
			out[r.Kind+":"+strings.SplitN(r.Key, "|", 2)[0]] = r.Action
		}
		return out
	}
	if a := actions(res); a["group:edge"] != "create" || a["monitor:new"] != "create" {
		t.Fatalf("preview results: %v", res)
	}
	res, err = svc.ImportConfig(ctx, doc)
	if err != nil {
		t.Fatal(err)
	}
	a := map[string]string{}
	for _, r := range res {
		a[r.Kind+":"+r.Key] = r.Action
	}
	want := map[string]string{
		"group:root": "skip", "group:edge": "create", "group:edge-child": "create",
		"group:lost": "error", "group:badiv": "error", "group:gone": "skip",
	}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("%s: want %s, got %q (%v)", k, v, a[k], res)
		}
	}
	rows, _ = svc.ListStatus(ctx)
	names := map[string]app.StatusRow{}
	for _, r := range rows {
		names[r.Name] = r
	}
	if _, ok := names["new"]; !ok || len(rows) != 2 {
		t.Fatalf("after import: %v", rows)
	}
	errs := 0
	for _, r := range res {
		if r.Kind == "monitor" && r.Action == "error" {
			errs++
		}
	}
	if errs != 2 {
		t.Fatalf("want 2 monitor errors (bad interval, bad type), got %d: %v", errs, res)
	}
	// Run again: everything exists.
	res, _ = svc.ImportConfig(ctx, config.ImportDoc{Monitors: doc.Monitors[:2]})
	for _, r := range res {
		if r.Action != "skip" {
			t.Fatalf("second import must skip: %v", res)
		}
	}
}

func TestGroupsAndMonitorsValidation(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	if _, err := svc.CreateGroup(ctx, "", "", 0); err == nil {
		t.Fatal("empty name")
	}
	if _, err := svc.CreateGroup(ctx, "g", "", 7*time.Second); err == nil {
		t.Fatal("invalid interval")
	}
	if _, err := svc.CreateGroup(ctx, "g", "none", 0); err == nil {
		t.Fatal("missing parent")
	}
	g, err := svc.CreateGroup(ctx, "g", "", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateGroup(ctx, "child", g.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "x", Interval: 7 * time.Second}); err == nil {
		t.Fatal("invalid monitor interval")
	}
	if _, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: "gopher", Target: "x"}); err == nil {
		t.Fatal("bad type")
	}
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "x", GroupID: g.ID, HostName: "h", SpreadN: 3})
	if err != nil || m.SpreadN != 3 || m.PrimaryGroup != g.ID {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestTokensAndStatusPages(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	tok, secret, err := svc.CreateToken(ctx, "ci", domain.RoleViewer)
	if err != nil || secret == "" {
		t.Fatal(err)
	}
	list, err := svc.ListTokens(ctx)
	if err != nil || len(list) != 1 || list[0].Hash != "" {
		t.Fatalf("list must clear hashes: %+v %v", list, err)
	}
	if err := svc.RevokeToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpsertStatusPage(ctx, domain.StatusPage{Slug: "/", Title: "x"}); err == nil {
		t.Fatal("empty slug")
	}
	sp, err := svc.UpsertStatusPage(ctx, domain.StatusPage{Slug: "/Ops/", Title: "Ops", Public: true})
	if err != nil || sp.Slug != "ops" {
		t.Fatalf("%+v %v", sp, err)
	}
	if _, err := svc.PublicStatusPage(ctx, "OPS"); err != nil {
		t.Fatalf("slug lookup ignores case: %v", err)
	}
	pages, err := svc.ListStatusPages(ctx)
	if err != nil || len(pages) != 1 {
		t.Fatalf("%v %v", pages, err)
	}
	if err := svc.DeleteStatusPage(ctx, sp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PublicStatusPage(ctx, "ops"); err == nil {
		t.Fatal("deleted page still served")
	}
}

func TestAvailabilityBucketsRetention(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	m := monitor(t, svc, "web")
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		at := now.Add(-time.Duration(5-i) * time.Minute)
		outcome := domain.OutcomeOK
		if i == 2 {
			outcome = domain.OutcomeFail
		}
		if err := st.ApplyObservation(ctx, domain.Observation{
			ID: domain.ObservationID(domain.NewID()), MonitorID: m.ID, StartedAt: at.Add(-time.Millisecond), FinishedAt: at,
			Outcome: outcome, Sent: 1, OK: 1, RTTsNs: []int64{int64(time.Millisecond)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := svc.Availability(ctx, m.ID, now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.UpNs <= 0 || rep.Coverage <= 0 {
		t.Fatalf("availability: %+v", rep)
	}
	if err := svc.SetMaintenance(ctx, m.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pause(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Availability(ctx, m.ID, now.Add(-time.Hour), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Availability(ctx, "none", now.Add(-time.Hour), now); err == nil {
		t.Fatal("unknown monitor")
	}
	if _, err := svc.Buckets(ctx, m.ID, "", now.Add(-time.Hour), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}
	h := svc.Health(ctx)
	for _, k := range []string{"ok", "version", "spool_full", "spool_size", "active_workers"} {
		if _, ok := h[k]; !ok {
			t.Fatalf("health lacks %s: %v", k, h)
		}
	}
}

// opsless hides the ops methods, as a store without them would.
type opsless struct{ store.Store }

func TestServiceWithoutOpsStore(t *testing.T) {
	base, _ := setupSvc(t)
	svc := &app.Service{Store: opsless{base.Store}}
	ctx := context.Background()
	if svc.Auther() != nil {
		t.Fatal("Auther without a token store")
	}
	if _, _, err := svc.CreateToken(ctx, "x", domain.RoleAdmin); err == nil {
		t.Fatal("CreateToken")
	}
	checks := []error{
		func() error { _, err := svc.ListTokens(ctx); return err }(),
		svc.RevokeToken(ctx, "x"),
		svc.DrainOutbox(ctx, reg()),
		func() error { _, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{}); return err }(),
		func() error { _, err := svc.ListNotifyChannels(ctx); return err }(),
		func() error { _, err := svc.UpsertStatusPage(ctx, domain.StatusPage{}); return err }(),
		func() error { _, err := svc.ListStatusPages(ctx); return err }(),
		svc.DeleteStatusPage(ctx, "x"),
		func() error { _, err := svc.PublicStatusPage(ctx, "x"); return err }(),
		func() error { _, err := svc.ListIncidents(ctx, "x", 1); return err }(),
		func() error { _, err := svc.ExpireMaintenance(ctx); return err }(),
		func() error { _, err := svc.Buckets(ctx, "x", "", time.Time{}, time.Time{}); return err }(),
		func() error { _, err := svc.CheckNow(ctx, "x"); return err }(),
	}
	for i, err := range checks {
		if err == nil {
			t.Errorf("call %d: want an error without ops support", i)
		}
	}
	if err := svc.HandleStateChange(ctx, domain.Monitor{}, domain.StateHealthy, domain.StateDown, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureRoot(ctx); err != nil {
		t.Fatalf("EnsureRoot through the generic path: %v", err)
	}
}

// failingOutbox refuses every enqueue.
type failingOutbox struct{ *store.SQLite }

func (failingOutbox) EnqueueOutbox(context.Context, domain.NotifyOutboxItem) error {
	return errors.New("disk full")
}

func TestEnqueueErrorReported(t *testing.T) {
	base, st := setupSvc(t)
	svc := &app.Service{Store: failingOutbox{st}, Clock: clock.NewFake(t0)}
	ctx := context.Background()
	if _, err := base.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "h", Type: "webhook", Enabled: true, Params: map[string]string{"url": "http://127.0.0.1:9/"}}); err != nil {
		t.Fatal(err)
	}
	m := monitor(t, base, "web")
	if err := svc.HandleStateChange(ctx, m, domain.StateHealthy, domain.StateDown, "x"); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("a failed enqueue must be reported, got %v", err)
	}
}
