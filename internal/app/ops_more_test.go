package app_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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
	if err := svc.HandleStateChange(ctx, svc.Store, m, domain.StateChange{Prev: domain.StateHealthy, Next: domain.StateDown, Message: "boom", At: t0}); err != nil {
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
	if err := svc.HandleStateChange(ctx, svc.Store, m, domain.StateChange{Prev: domain.StateHealthy, Next: domain.StateDown, Message: "boom", At: t0}); err != nil {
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
	if err := svc.HandleStateChange(ctx, svc.Store, m, domain.StateChange{Prev: domain.StateHealthy, Next: domain.StateDown, Message: "x", At: t0}); err != nil {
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

// TestTextThatNoDatabaseTakes gives each name a control character. PostgreSQL
// takes no NUL, and SQLite does: both must refuse it.
func TestTextThatNoDatabaseTakes(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := t.Context()
	page := domain.StatusPage{Slug: "s", Title: "T"}
	edited := func(edit func(*domain.StatusPage)) error {
		sp := page
		edit(&sp)
		_, err := svc.UpsertStatusPage(ctx, sp)
		return err
	}
	const bad = "a\x00b"
	for what, err := range map[string]error{
		"group":         second(svc.CreateGroup(ctx, bad, "", 0)),
		"group tag":     second(svc.CreateGroup(ctx, "g", "", 0, bad)),
		"host":          second(svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckTCP, Target: "192.0.2.1:1", HostName: bad})),
		"channel":       second(svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: bad})),
		"channel id":    second(svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{ID: bad})),
		"page id":       edited(func(sp *domain.StatusPage) { sp.ID = bad }),
		"page slug":     edited(func(sp *domain.StatusPage) { sp.Slug = bad }),
		"page title":    edited(func(sp *domain.StatusPage) { sp.Title = bad }),
		"page branding": edited(func(sp *domain.StatusPage) { sp.Branding = bad }),
		"page note":     edited(func(sp *domain.StatusPage) { sp.IncidentNote = bad }),
	} {
		wantInvalid(t, what, err, "holds a control character")
	}
	_, _, err := svc.CreateToken(ctx, bad, domain.RoleViewer)
	wantInvalid(t, "token", err, "holds a control character")
	if err := edited(func(sp *domain.StatusPage) { sp.IncidentNote = "two\r\n\tlines" }); err != nil {
		t.Errorf("a note of two lines: %v", err)
	}
}

func second[T any](_ T, err error) error { return err }

// TestTimesAreNotTheClients sends a time that no list could show.
func TestTimesAreNotTheClients(t *testing.T) {
	svc, st := setupSvc(t)
	clk := clock.NewFake(t0)
	svc.Clock = clk
	ctx := t.Context()
	absurd := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	for range 2 { // a new one with an ID of the client, and an update of it
		ch, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{ID: "c1", Name: "c", Type: "webhook", CreatedAt: absurd})
		if err != nil || !ch.CreatedAt.Equal(t0) {
			t.Errorf("channel: %v %v", ch.CreatedAt, err)
		}
		sp, err := svc.UpsertStatusPage(ctx, domain.StatusPage{ID: "p1", Slug: "s", Title: "T", CreatedAt: absurd, UpdatedAt: absurd})
		if err != nil || !sp.CreatedAt.Equal(t0) || !sp.UpdatedAt.Equal(clk.Now()) {
			t.Errorf("page: %v %v %v", sp.CreatedAt, sp.UpdatedAt, err)
		}
		clk.Advance(time.Hour)
	}
	chs, err := st.ListNotifyChannels(ctx)
	if err != nil || len(chs) != 1 || !chs[0].CreatedAt.Equal(t0) {
		t.Errorf("stored: %+v %v", chs, err)
	}
	if _, err := svc.UpsertStatusPage(ctx, domain.StatusPage{ID: "p2", Slug: "s", Title: "T"}); err == nil {
		t.Error("two pages with one slug")
	}
}

// countReads counts the reads of the monitor list.
type countReads struct {
	store.Store
	n atomic.Int32
}

func (c *countReads) ListMonitors(ctx context.Context) ([]domain.Monitor, error) {
	c.n.Add(1)
	return c.Store.ListMonitors(ctx)
}

// TestManyReadersCauseOneRead loads a public page many times at once, as anyone
// can. The reads would else hold up the checks.
func TestManyReadersCauseOneRead(t *testing.T) {
	svc, st := setupSvc(t)
	m := monitor(t, svc, "web")
	if _, err := svc.UpsertStatusPage(t.Context(), domain.StatusPage{Slug: "ops", Title: "Ops", Public: true, MonitorIDs: []domain.MonitorID{m.ID}}); err != nil {
		t.Fatal(err)
	}
	reads := &countReads{Store: st}
	svc.Store = reads
	began := time.Now()
	left, leave := context.WithCancel(t.Context())
	leave() // the first reader is gone before its answer: the others must not notice
	_, _ = svc.RecentStatus(left)
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if page, err := svc.PublicStatusPage(t.Context(), "ops"); err != nil || len(page.Monitors) != 1 {
				t.Errorf("%+v %v", page, err)
			}
		})
	}
	wg.Wait()
	if most := 1 + int32(time.Since(began)/time.Second); reads.n.Load() > most {
		t.Fatalf("101 readers caused %d reads, want %d at most", reads.n.Load(), most)
	}
	before := reads.n.Load()
	svc.StatusChanged()
	if _, err := svc.RecentStatus(t.Context()); err != nil || reads.n.Load() != before+1 {
		t.Fatalf("after a change: %d reads, %v; want one more than %d", reads.n.Load(), err, before)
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
	svc.StatusChanged() // the API does this after each write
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
		if _, err := st.ApplyObservation(ctx, domain.Observation{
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
	if err := svc.HandleStateChange(ctx, svc.Store, m, domain.StateChange{Prev: domain.StateHealthy, Next: domain.StateDown, Message: "x", At: t0}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("a failed enqueue must be reported, got %v", err)
	}
}

// noMonitors takes a host and an endpoint, and fails at the monitor.
type noMonitors struct{ store.Store }

func (s noMonitors) InTx(ctx context.Context, fn func(store.Store) error) error {
	return s.Store.InTx(ctx, func(tx store.Store) error { return fn(noMonitors{tx}) })
}

func (noMonitors) UpsertMonitor(context.Context, domain.Monitor) error {
	return errors.New("disk full")
}

func TestFailedAddLeavesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := &app.Service{Store: noMonitors{st}}
	if _, err := svc.AddMonitor(t.Context(), app.AddMonitorRequest{Name: "m", Type: domain.CheckTCP, Target: "192.0.2.1:22"}); err == nil {
		t.Fatal("the add did not fail")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hosts, endpoints int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM hosts), (SELECT count(*) FROM endpoints)`).Scan(&hosts, &endpoints); err != nil || hosts != 0 || endpoints != 0 {
		t.Fatalf("left behind: %d hosts and %d endpoints (%v)", hosts, endpoints, err)
	}
}

// noPurge fails to delete old rows, as a read-only database does.
type noPurge struct{ store.Store }

func (noPurge) PurgeRetention(context.Context, time.Time) error { return errors.New("read-only") }

func TestRetentionMakesRoomInTheSpoolFirst(t *testing.T) {
	svc, st := setupSvc(t)
	hs, _, _ := hookServer(t, 200)
	m, err := svc.AddMonitor(t.Context(), app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: hs.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckNow(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	before := svc.Spool.Size()
	svc.Store = noPurge{st}
	if err := svc.RunRetention(t.Context()); err == nil || svc.Spool.Size() >= before {
		t.Fatalf("err = %v, spool %d bytes, was %d: want the error, and room", err, svc.Spool.Size(), before)
	}
}

// TestServiceUsesItsClock runs the timed work on a clock that is years off.
func TestServiceUsesItsClock(t *testing.T) {
	svc, st := setupSvc(t)
	clk := clock.NewFake(time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC))
	svc.Clock, st.Clock = clk, clk
	ctx := t.Context()
	m := monitor(t, svc, "web")
	if err := svc.SetMaintenance(ctx, m.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if rows, err := svc.ListStatus(ctx); err != nil || !rows[0].Maintenance {
		t.Fatalf("in the window: %+v %v", rows, err)
	}
	if ids, err := svc.ExpireMaintenance(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("expired in the window: %v %v", ids, err)
	}
	clk.Advance(61 * time.Minute)
	if rows, err := svc.ListStatus(ctx); err != nil || rows[0].Maintenance {
		t.Fatalf("after the window: %+v %v", rows, err)
	}
	if ids, err := svc.ExpireMaintenance(ctx); err != nil || len(ids) != 1 {
		t.Fatalf("not expired after the window: %v %v", ids, err)
	}

	for _, age := range []time.Duration{domain.RawRetention - time.Hour, domain.RawRetention + time.Hour} {
		if _, err := st.ApplyObservation(ctx, domain.Observation{ID: domain.ObservationID(age.String()), MonitorID: m.ID, FinishedAt: clk.Now().Add(-age), Outcome: domain.OutcomeOK}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}
	if obs, err := svc.History(ctx, m.ID, 10); err != nil || len(obs) != 1 {
		t.Fatalf("after the purge: %+v %v, want the newer result only", obs, err)
	}
}
