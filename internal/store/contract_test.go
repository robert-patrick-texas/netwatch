package store_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/rollup"
	"netwatch/internal/store"
)

// The backend contract runs the same cases on SQLite and on PostgreSQL.
// The PostgreSQL cases run only when NETWATCH_TEST_PG_DSN is set, for example
//
//	NETWATCH_TEST_PG_DSN="host=/var/run/postgresql dbname=postgres user=$USER" go test ./internal/store/
//
// The role needs CREATEDB. Each run creates its own database, named
// netwatch_test_<random hex>, with an ICU en-US collation when the server
// has ICU, so a query that sorts text by the database collation fails here.
// The run drops the database at the end.

// fullStore is a store.Store with the helpers of export_test.go.
type fullStore interface {
	store.Store
	Exec(ctx context.Context, q string, args ...any) error
	ExecTx(ctx context.Context, q string) error
	Count(ctx context.Context, q string, args ...any) (int, error)
	SetClock(c clock.Clock)
	MergeRollup(ctx context.Context, b domain.LatencyBucket) error
	Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error
	GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error)
	DB() *sql.DB
}

var (
	_ fullStore = (*store.SQLite)(nil)
	_ fullStore = (*store.Postgres)(nil)
)

type backend struct {
	name string
	open func(t *testing.T) fullStore // a new, empty store
}

var allTables = "hosts, endpoints, groups, monitors, observations, alert_state, latency_buckets, " +
	"api_tokens, incidents, notify_channels, notify_outbox, status_pages, monitor_exclusions"

func backends(t *testing.T) []backend {
	sqlite := backend{"sqlite", func(t *testing.T) fullStore {
		s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "t.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}}
	dsn := os.Getenv("NETWATCH_TEST_PG_DSN")
	if dsn == "" {
		return []backend{sqlite, {"postgres", func(t *testing.T) fullStore {
			t.Skip("NETWATCH_TEST_PG_DSN not set")
			return nil
		}}}
	}
	connStr := pgTestDatabase(t, dsn)
	return []backend{sqlite, {"postgres", func(t *testing.T) fullStore {
		p, err := store.OpenPostgres(ctx, connStr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		if err := p.Exec(ctx, "TRUNCATE "+allTables); err != nil {
			t.Fatal(err)
		}
		return p
	}}}
}

// pgTestDatabase creates a database for this run and returns a connection
// string for it. The database is dropped when the test ends.
func pgTestDatabase(t *testing.T, dsn string) string {
	t.Helper()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	if err := admin.Ping(); err != nil {
		t.Fatalf("NETWATCH_TEST_PG_DSN is set, but PostgreSQL does not answer: %v", err)
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		t.Fatal(err)
	}
	name := "netwatch_test_" + hex.EncodeToString(rnd[:])
	if _, err := admin.Exec("CREATE DATABASE " + name +
		" TEMPLATE template0 ENCODING 'UTF8' LOCALE_PROVIDER icu ICU_LOCALE 'en-US'"); err != nil {
		t.Logf("no ICU collation (%v): using the server default", err)
		if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		// Every store is closed by now. WITH (FORCE) fails when an autovacuum
		// worker is in the database: the role may not stop it. A plain DROP waits.
		if _, err := admin.Exec("DROP DATABASE IF EXISTS " + name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if strings.Contains(dsn, "://") {
		u, err := url.Parse(dsn)
		must(t, err)
		u.Path = "/" + name
		return u.String()
	}
	return dsn + " dbname=" + name // the last one counts
}

func TestBackendContract(t *testing.T) {
	cases := []struct {
		name string
		fn   func(t *testing.T, st fullStore)
	}{
		{"inventory", caseInventory},
		{"pause_and_maintenance", casePauseMaintenance},
		{"observations", caseObservations},
		{"observation_default_limit", caseObservationDefaultLimit},
		{"alert_state", caseAlertState},
		{"list_latest", caseListLatest},
		{"buckets", caseBuckets},
		{"retention", caseRetention},
		{"compaction", caseCompaction},
		{"purge_after_long_downtime", casePurgeAfterLongDowntime},
		{"purge_builds_whole_windows", casePurgeBuildsWholeWindows},
		{"apply_observation_once", caseApplyObservationOnce},
		{"tokens", caseTokens},
		{"incidents", caseIncidents},
		{"notify_channels", caseNotifyChannels},
		{"outbox", caseOutbox},
		{"status_pages", caseStatusPages},
		{"root_group_and_migrate", caseRootGroupMigrate},
		{"update_monitor", caseUpdateMonitor},
		{"delete_monitor", caseDeleteMonitor},
		{"delete_monitor_during_checks", caseDeleteDuringChecks},
		{"page_edit_during_delete", casePageEditDuringDelete},
		{"delete_group", caseDeleteGroup},
		{"no_monitor_no_rows", caseNoMonitor},
		{"pause_history", casePauseHistory},
		{"maintenance_history", caseMaintenanceHistory},
		{"list_exclusions", caseListExclusions},
		{"observations_between", caseObservationsBetween},
	}
	for _, b := range backends(t) {
		for _, c := range cases {
			t.Run(b.name+"/"+c.name, func(t *testing.T) {
				c.fn(t, b.open(t))
			})
		}
	}
}

var (
	base = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	zone = time.FixedZone("UTC-5", -5*3600)
	ctx  = context.Background()
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func sameTime(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s = %s, want %s", what, got.Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano))
	}
	if got.Location() != time.UTC {
		t.Errorf("%s location = %s, want UTC", what, got.Location())
	}
}

func apply(t *testing.T, st fullStore, o domain.Observation) {
	t.Helper()
	_, err := st.ApplyObservation(ctx, o)
	must(t, err)
}

func seedMonitor(t *testing.T, st fullStore, id domain.MonitorID) {
	t.Helper()
	must(t, st.UpsertMonitor(ctx, domain.Monitor{
		ID: id, EndpointID: "e1", PrimaryGroup: "g1", Name: "monitor " + string(id),
		Type: domain.CheckICMP, CreatedAt: base, UpdatedAt: base,
	}))
}

func caseInventory(t *testing.T, st fullStore) {
	created := base.In(zone).Add(123456 * time.Microsecond)
	for _, id := range []domain.HostID{"h2", "h1"} {
		must(t, st.UpsertHost(ctx, domain.Host{ID: id, Name: "host " + string(id), Tags: []string{"lab"}, CreatedAt: created, UpdatedAt: created}))
	}
	later := created.Add(time.Hour)
	must(t, st.UpsertHost(ctx, domain.Host{ID: "h2", Name: "renamed", CreatedAt: later, UpdatedAt: later}))
	// No code reads the hosts yet. An upsert keeps created_at.
	for q, want := range map[string]int{
		`SELECT count(*) FROM hosts`: 2,
		`SELECT count(*) FROM hosts WHERE id='h1' AND tags='["lab"]' AND created_at=updated_at`:                 1,
		`SELECT count(*) FROM hosts WHERE id='h2' AND name='renamed' AND tags='null' AND created_at<updated_at`: 1,
	} {
		if n, err := st.Count(ctx, q); err != nil || n != want {
			t.Errorf("%s: %d %v, want %d", q, n, err, want)
		}
	}

	for _, id := range []domain.EndpointID{"e2", "e1"} {
		must(t, st.UpsertEndpoint(ctx, domain.Endpoint{ID: id, HostID: "h1", Name: "ep", Target: "192.0.2.1", IPFamily: domain.IPAny, CreatedAt: created, UpdatedAt: created}))
	}
	eps, err := st.ListEndpoints(ctx)
	must(t, err)
	if len(eps) != 2 || eps[0].ID != "e1" || eps[1].ID != "e2" {
		t.Fatalf("endpoints = %+v", eps)
	}
	e, err := st.GetEndpoint(ctx, "e1")
	must(t, err)
	if e.HostID != "h1" || e.Target != "192.0.2.1" || e.IPFamily != domain.IPAny {
		t.Errorf("endpoint = %+v", e)
	}
	sameTime(t, "endpoint created_at", e.CreatedAt, created)
	if _, err := st.GetEndpoint(ctx, "nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing endpoint err = %v, want sql.ErrNoRows", err)
	}

	must(t, st.UpsertGroup(ctx, domain.Group{ID: "g2", ParentID: new(domain.GroupID("g1")), Name: "child", IntervalNs: int64(30 * time.Second)}))
	must(t, st.UpsertGroup(ctx, domain.Group{ID: "g1", Name: "root"}))
	groups, err := st.ListGroups(ctx)
	must(t, err)
	if len(groups) != 2 || groups[0].ID != "g1" || groups[1].ID != "g2" {
		t.Fatalf("groups = %+v", groups)
	}
	if groups[0].ParentID != nil || groups[0].IntervalNs != 0 {
		t.Errorf("root group = %+v", groups[0])
	}
	if groups[1].ParentID == nil || *groups[1].ParentID != "g1" || groups[1].IntervalNs != int64(30*time.Second) {
		t.Errorf("child group = %+v", groups[1])
	}
	// A row that a person wrote, with only the columns it must have. An error
	// here would stop every check.
	must(t, st.Exec(ctx, `INSERT INTO groups(id,name) VALUES('g3','by hand')`))
	groups, err = st.ListGroups(ctx)
	if err != nil || len(groups) != 3 || groups[2].Name != "by hand" || groups[2].ParentID != nil || groups[2].Tags != nil {
		t.Errorf("group written by hand: %+v, %v", groups, err)
	}
	must(t, st.Exec(ctx, `DELETE FROM groups WHERE id='g3'`))

	until := base.In(zone).Add(2*time.Hour + 500*time.Millisecond)
	m1 := domain.Monitor{
		ID: "m1", EndpointID: "e1", PrimaryGroup: "g1", DisplayGroups: []domain.GroupID{"g2"},
		Name: "web", Type: domain.CheckHTTP, Params: map[string]string{"url": "https://example.com/"},
		IntervalNs: int64(time.Minute), TimeoutNs: int64(5 * time.Second), SpreadN: 3,
		FailThreshold: 3, RecoverThreshold: 2, Tags: []string{"web"}, CreatedAt: created, UpdatedAt: created,
	}
	m2 := domain.Monitor{ID: "m2", EndpointID: "e2", PrimaryGroup: "g1", Name: "ping", Type: domain.CheckICMP,
		Paused: true, MaintenanceUntil: &until, CreatedAt: created, UpdatedAt: created}
	must(t, st.UpsertMonitor(ctx, m2))
	must(t, st.UpsertMonitor(ctx, m1))
	got, err := st.GetMonitor(ctx, "m1")
	must(t, err)
	if got.EndpointID != "e1" || got.PrimaryGroup != "g1" || !reflect.DeepEqual(got.DisplayGroups, m1.DisplayGroups) ||
		got.Name != "web" || got.Type != domain.CheckHTTP || !reflect.DeepEqual(got.Params, m1.Params) ||
		got.IntervalNs != m1.IntervalNs || got.TimeoutNs != m1.TimeoutNs || got.SpreadN != 3 ||
		got.FailThreshold != 3 || got.RecoverThreshold != 2 || got.Paused || got.MaintenanceUntil != nil ||
		!reflect.DeepEqual(got.Tags, m1.Tags) {
		t.Errorf("monitor m1 = %+v", got)
	}
	sameTime(t, "monitor created_at", got.CreatedAt, created)
	got2, err := st.GetMonitor(ctx, "m2")
	must(t, err)
	if !got2.Paused || got2.MaintenanceUntil == nil {
		t.Fatalf("monitor m2 = %+v", got2)
	}
	sameTime(t, "maintenance_until", *got2.MaintenanceUntil, until)
	m2.Name = "ping renamed"
	must(t, st.UpsertMonitor(ctx, m2))
	mons, err := st.ListMonitors(ctx)
	must(t, err)
	if len(mons) != 2 || mons[0].ID != "m1" || mons[1].ID != "m2" || mons[1].Name != "ping renamed" {
		t.Fatalf("monitors = %+v", mons)
	}
	if _, err := st.GetMonitor(ctx, "nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing monitor err = %v, want sql.ErrNoRows", err)
	}
}

func casePauseMaintenance(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	seedMonitor(t, st, "m2")
	must(t, st.SetPaused(ctx, "m1", true))
	if m, _ := st.GetMonitor(ctx, "m1"); !m.Paused {
		t.Error("SetPaused(true) did not pause")
	}
	must(t, st.SetPaused(ctx, "m1", false))
	if m, _ := st.GetMonitor(ctx, "m1"); m.Paused {
		t.Error("SetPaused(false) did not resume")
	}
	if err := st.SetPaused(ctx, "nope", true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetPaused on a missing monitor: %v, want ErrNotFound", err)
	}
	if err := st.SetMaintenance(ctx, "nope", nil); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetMaintenance on a missing monitor: %v, want ErrNotFound", err)
	}
	// m1 ends on a whole second; "now" is half a second later in the same second.
	must(t, st.SetMaintenance(ctx, "m1", new(base.In(zone))))
	must(t, st.SetMaintenance(ctx, "m2", new(base.Add(2*time.Second))))
	m, err := st.GetMonitor(ctx, "m1")
	must(t, err)
	if m.MaintenanceUntil == nil {
		t.Fatal("maintenance not set")
	}
	sameTime(t, "maintenance_until", *m.MaintenanceUntil, base)
	ids, err := st.ClearExpiredMaintenance(ctx, base.Add(500*time.Millisecond))
	must(t, err)
	if !reflect.DeepEqual(ids, []domain.MonitorID{"m1"}) {
		t.Fatalf("expired = %v, want [m1]", ids)
	}
	if m, _ := st.GetMonitor(ctx, "m1"); m.MaintenanceUntil != nil {
		t.Error("m1 maintenance not cleared")
	}
	if m, _ := st.GetMonitor(ctx, "m2"); m.MaintenanceUntil == nil {
		t.Error("m2 maintenance cleared too early")
	}
	ids, err = st.ClearExpiredMaintenance(ctx, base.Add(time.Second))
	must(t, err)
	if len(ids) != 0 {
		t.Errorf("second clear = %v, want none", ids)
	}
	must(t, st.SetMaintenance(ctx, "m2", nil))
	if m, _ := st.GetMonitor(ctx, "m2"); m.MaintenanceUntil != nil {
		t.Error("SetMaintenance(nil) did not clear")
	}
}

func obsAt(id string, mon domain.MonitorID, fin time.Time) domain.Observation {
	return domain.Observation{
		ID: domain.ObservationID(id), MonitorID: mon, ScheduledAt: fin.Add(-time.Second),
		StartedAt: fin.Add(-500 * time.Millisecond), FinishedAt: fin, Outcome: domain.OutcomeOK, Sent: 1, OK: 1,
	}
}

func obsIDs(list []domain.Observation) []string {
	out := []string{}
	for _, o := range list {
		out = append(out, string(o.ID))
	}
	return out
}

func caseObservations(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	seedMonitor(t, st, "m2")
	full := domain.Observation{
		ID: "o1", MonitorID: "m1", ScheduledAt: base.In(zone), StartedAt: base.In(zone).Add(time.Millisecond),
		FinishedAt: base.In(zone), ElapsedNs: 12345, Outcome: domain.OutcomeTimeout, Message: "timeout after 1s",
		Sent: 4, OK: 2, Timeouts: 2, NeverAttempted: 1, RTTsNs: []int64{1_000_000, 2_000_000}, JitterNs: 500,
		HTTPStatus: 503, ResolvedIP: "2001:db8::1", CollectorSelf: true,
	}
	apply(t, st, full)
	apply(t, st, full) // a replay is ignored
	apply(t, st, obsAt("o2", "m1", base.Add(500*time.Millisecond)))
	apply(t, st, obsAt("o3", "m1", base.Add(250*time.Millisecond)))
	apply(t, st, obsAt("o4", "m1", base.Add(-time.Second)))
	apply(t, st, obsAt("t-a", "m1", base.Add(-2*time.Second)))
	apply(t, st, obsAt("t-b", "m1", base.Add(-2*time.Second)))
	apply(t, st, obsAt("other", "m2", base))

	list, err := st.ListObservations(ctx, "m1", 10)
	must(t, err)
	want := []string{"o2", "o3", "o1", "o4", "t-b", "t-a"}
	if got := obsIDs(list); !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v (newest first, then id)", got, want)
	}
	got := list[2]
	if got.ElapsedNs != 12345 || got.Outcome != domain.OutcomeTimeout || got.Message != full.Message ||
		got.Sent != 4 || got.OK != 2 || got.Timeouts != 2 || got.NeverAttempted != 1 ||
		!reflect.DeepEqual(got.RTTsNs, full.RTTsNs) || got.JitterNs != 500 || got.HTTPStatus != 503 ||
		got.ResolvedIP != "2001:db8::1" || !got.CollectorSelf {
		t.Errorf("round trip = %+v", got)
	}
	sameTime(t, "scheduled_at", got.ScheduledAt, full.ScheduledAt)
	sameTime(t, "started_at", got.StartedAt, full.StartedAt)
	sameTime(t, "finished_at", got.FinishedAt, full.FinishedAt)
	if list[0].RTTsNs != nil || list[0].CollectorSelf {
		t.Errorf("plain observation = %+v", list[0])
	}
	list, err = st.ListObservations(ctx, "m1", 2)
	must(t, err)
	if got := obsIDs(list); !reflect.DeepEqual(got, []string{"o2", "o3"}) {
		t.Errorf("limit 2 = %v", got)
	}
	list, err = st.ListObservations(ctx, "nope", 10)
	must(t, err)
	if len(list) != 0 {
		t.Errorf("unknown monitor = %v", list)
	}
}

func caseObservationDefaultLimit(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	for i := 0; i < 51; i++ {
		apply(t, st, obsAt(string(rune('A'+i/26))+string(rune('a'+i%26)), "m1", base.Add(time.Duration(i)*time.Second)))
	}
	list, err := st.ListObservations(ctx, "m1", 0)
	must(t, err)
	if len(list) != 50 {
		t.Fatalf("limit 0 returned %d, want the default 50", len(list))
	}
	sameTime(t, "newest", list[0].FinishedAt, base.Add(50*time.Second))
}

func caseAlertState(t *testing.T, st fullStore) {
	got, err := st.GetAlertState(ctx, "m1")
	must(t, err)
	if got.MonitorID != "m1" || got.State != domain.StateUnknown {
		t.Errorf("missing state = %+v, want unknown", got)
	}
	seedMonitor(t, st, "m1")
	in := domain.AlertState{MonitorID: "m1", State: domain.StateDown, ConsecutiveFail: 3, ConsecutiveOK: 0,
		LastOutcome: domain.OutcomeTimeout, LastAt: base.In(zone).Add(time.Microsecond), UpdatedAt: base}
	must(t, st.PutAlertState(ctx, in))
	in.State, in.ConsecutiveFail, in.ConsecutiveOK = domain.StateHealthy, 0, 2
	must(t, st.PutAlertState(ctx, in))
	got, err = st.GetAlertState(ctx, "m1")
	must(t, err)
	if got.State != domain.StateHealthy || got.ConsecutiveFail != 0 || got.ConsecutiveOK != 2 || got.LastOutcome != domain.OutcomeTimeout {
		t.Errorf("state = %+v", got)
	}
	sameTime(t, "last_at", got.LastAt, in.LastAt)
	sameTime(t, "updated_at", got.UpdatedAt, base)
	all, err := st.ListAlertStates(ctx)
	must(t, err)
	if !reflect.DeepEqual(all, []domain.AlertState{got}) {
		t.Errorf("list = %+v, want only %+v", all, got)
	}
}

// caseListLatest checks that each monitor gets its own last result and outcomes.
func caseListLatest(t *testing.T, st fullStore) {
	for _, id := range []domain.MonitorID{"m2", "m1", "no result"} {
		seedMonitor(t, st, id)
	}
	put := func(id string, mon domain.MonitorID, at time.Duration, out domain.Outcome, edit func(*domain.Observation)) {
		t.Helper()
		o := obsAt(id, mon, base.Add(at))
		o.Outcome = out
		if edit != nil {
			edit(&o)
		}
		apply(t, st, o)
	}
	put("a4", "m1", 3*time.Minute, domain.OutcomeTimeout, func(o *domain.Observation) {
		o.Message, o.RTTsNs, o.JitterNs, o.CollectorSelf = "slow, very", []int64{7, 8}, 9, true
	})
	put("a1", "m1", 0, domain.OutcomeError, nil)
	put("a3", "m1", time.Minute, domain.OutcomeFail, nil) // the same time as a2: the ID decides
	put("a2", "m1", time.Minute, domain.OutcomeDegraded, nil)
	put("b1", "m2", time.Hour, domain.OutcomeOK, func(o *domain.Observation) { o.RTTsNs = nil })

	got, err := st.ListLatest(ctx, 3)
	must(t, err)
	want := []domain.Latest{
		{MonitorID: "m1", FinishedAt: base.Add(3 * time.Minute), Outcome: domain.OutcomeTimeout, Message: "slow, very", RTTsNs: []int64{7, 8}, JitterNs: 9, CollectorSelf: true,
			Recent: []domain.Outcome{domain.OutcomeDegraded, domain.OutcomeFail, domain.OutcomeNotRun}},
		{MonitorID: "m2", FinishedAt: base.Add(time.Hour), Outcome: domain.OutcomeOK, Recent: []domain.Outcome{domain.OutcomeOK}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("latest = %+v\nwant     %+v", got, want)
	}
}

func bucket1m(mon domain.MonitorID, start time.Time, rtts ...int64) domain.LatencyBucket {
	s, e := rollup.Align1m(start)
	return rollup.FromObservation(mon, s, e, domain.Observation{Sent: len(rtts) + 1, OK: len(rtts), RTTsNs: rtts})
}

func caseBuckets(t *testing.T, st fullStore) {
	m := base.Add(time.Minute)
	must(t, st.MergeRollup(ctx, bucket1m("m1", m, 2_000_000, 4_000_000)))
	must(t, st.MergeRollup(ctx, bucket1m("m1", m.Add(10*time.Second), 1_000_000)))
	must(t, st.MergeRollup(ctx, bucket1m("m1", base, 3_000_000)))
	must(t, st.MergeRollup(ctx, bucket1m("m2", m, 9_000_000)))
	list, err := st.ListBuckets(ctx, "m1", domain.Bucket1m, base, base.Add(time.Hour))
	must(t, err)
	if len(list) != 2 {
		t.Fatalf("buckets = %+v", list)
	}
	sameTime(t, "first start", list[0].Start, base)
	b := list[1]
	sameTime(t, "start", b.Start, m)
	sameTime(t, "end", b.End, m.Add(time.Minute))
	if b.MonitorID != "m1" || b.Kind != domain.Bucket1m || b.Sent != 5 || b.OK != 3 || b.Lost != 2 ||
		b.SumRTTNs != 7_000_000 || b.MinRTTNs != 1_000_000 || b.MaxRTTNs != 4_000_000 || b.SampleCount != 2 {
		t.Errorf("merged bucket = %+v", b)
	}
	var total uint64
	for _, c := range b.Hist {
		total += c
	}
	if total != 3 {
		t.Errorf("hist total = %d, want 3", total)
	}
	// [from, to): a bound half a second after the start excludes or includes the bucket.
	half := m.Add(500 * time.Millisecond)
	list, err = st.ListBuckets(ctx, "m1", domain.Bucket1m, half, base.Add(time.Hour))
	must(t, err)
	if len(list) != 0 {
		t.Errorf("from %s: got %d buckets, want 0", half.Format(time.RFC3339Nano), len(list))
	}
	list, err = st.ListBuckets(ctx, "m1", domain.Bucket1m, base.Add(time.Second), half)
	must(t, err)
	if len(list) != 1 {
		t.Errorf("to %s: got %d buckets, want 1", half.Format(time.RFC3339Nano), len(list))
	}
	list, err = st.ListBuckets(ctx, "m1", domain.Bucket1m, base, m)
	must(t, err)
	if len(list) != 1 {
		t.Errorf("to is exclusive: got %d buckets, want 1", len(list))
	}
}

func caseRetention(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	now := base.Add(123 * time.Millisecond)
	rawCut := now.Add(-domain.RawRetention)
	apply(t, st, obsAt("keep", "m1", rawCut))
	apply(t, st, obsAt("drop", "m1", rawCut.Add(-time.Microsecond)))
	put := func(kind domain.BucketKind, start time.Time) {
		t.Helper()
		must(t, st.MergeRollup(ctx, domain.LatencyBucket{MonitorID: "m1", Kind: kind, Start: start, End: start.Add(time.Minute), Sent: 1, SampleCount: 1}))
	}
	cut1, _ := rollup.Align1m(now.Add(-domain.Bucket1mRetain))
	put(domain.Bucket1m, cut1.Add(time.Minute))
	put(domain.Bucket1m, cut1)
	cut15, _ := rollup.Align15m(now.Add(-domain.Bucket15mRetain))
	put(domain.Bucket15m, cut15.Add(15*time.Minute))
	put(domain.Bucket15m, cut15)
	put(domain.Bucket15m, now.Add(-31*24*time.Hour).Truncate(15*time.Minute))
	// An exclusion goes when it ended before the longest history kept.
	longest := now.Add(-domain.Bucket15mRetain)
	clk := clock.NewFake(longest.Add(-2 * time.Hour))
	st.SetClock(clk)
	must(t, st.SetMaintenance(ctx, "m1", new(longest.Add(-time.Hour))))
	clk.Set(longest.Add(-time.Minute))
	must(t, st.SetMaintenance(ctx, "m1", new(longest.Add(time.Second))))
	must(t, st.SetPaused(ctx, "m1", true))
	must(t, st.PurgeRetention(ctx, now))
	left, err := st.ListExclusions(ctx, "m1", longest.Add(-24*time.Hour), now)
	must(t, err)
	if len(left) != 2 || left[0].Kind != domain.ExclusionMaintenance || !left[0].End.Equal(longest.Add(time.Second)) || left[1].End != nil {
		t.Errorf("exclusions after purge = %+v, want the second maintenance and the open pause", left)
	}

	list, err := st.ListObservations(ctx, "m1", 10)
	must(t, err)
	if got := obsIDs(list); !reflect.DeepEqual(got, []string{"keep"}) {
		t.Errorf("raw after purge = %v, want [keep]", got)
	}
	// The buckets of the two results are newer than these.
	ones, err := st.ListBuckets(ctx, "m1", domain.Bucket1m, base.Add(-500*24*time.Hour), rawCut.Add(-time.Hour))
	must(t, err)
	if len(ones) != 1 || !ones[0].Start.Equal(cut1.Add(time.Minute)) {
		t.Errorf("1m after purge = %+v", ones)
	}
	fifteens, err := st.ListBuckets(ctx, "m1", domain.Bucket15m, base.Add(-500*24*time.Hour), rawCut.Add(-time.Hour))
	must(t, err)
	// The 1m window at the cut had no 15m bucket: the purge built it first.
	built, _ := rollup.Align15m(cut1)
	if len(fifteens) != 3 || !fifteens[0].Start.Equal(cut15.Add(15*time.Minute)) ||
		!fifteens[2].Start.Equal(built) || fifteens[2].Sent != 2 {
		t.Errorf("15m after purge = %+v", fifteens)
	}
}

func caseCompaction(t *testing.T, st fullStore) {
	now := time.Date(2026, 6, 1, 12, 7, 0, 0, time.UTC)
	start15, end15 := rollup.Align15m(now)
	for i := 0; i < 3; i++ {
		s := start15.Add(time.Duration(i) * time.Minute)
		must(t, st.MergeRollup(ctx, domain.LatencyBucket{
			MonitorID: "m1", Kind: domain.Bucket1m, Start: s, End: s.Add(time.Minute),
			Sent: 5, OK: 5, SampleCount: 1, SumRTTNs: 5e6, MinRTTNs: 1e6, MaxRTTNs: 1e6,
		}))
	}
	// No 15m bucket exists yet: a 1m merge does not create one.
	got, err := st.ListBuckets(ctx, "m1", domain.Bucket15m, start15, end15)
	must(t, err)
	if len(got) != 0 {
		t.Fatalf("15m before compaction = %+v", got)
	}
	must(t, st.Compact15m(ctx, "m1", now))
	must(t, st.Compact15m(ctx, "m1", now))
	got, err = st.ListBuckets(ctx, "m1", domain.Bucket15m, start15, end15)
	must(t, err)
	if len(got) != 1 || got[0].Sent != 15 || got[0].SampleCount != 3 {
		t.Fatalf("15m after two compactions = %+v, want Sent 15, SampleCount 3", got)
	}
	sameTime(t, "15m end", got[0].End, end15)
	// A late 1m write after compaction also lands in the 15m bucket.
	must(t, st.MergeRollup(ctx, bucket1m("m1", start15.Add(14*time.Minute+59*time.Second), 500_000)))
	got, err = st.ListBuckets(ctx, "m1", domain.Bucket15m, start15, end15)
	must(t, err)
	if len(got) != 1 || got[0].Sent != 17 || got[0].OK != 16 || got[0].SampleCount != 4 || got[0].MinRTTNs != 500_000 {
		t.Fatalf("15m after a late write = %+v, want Sent 17, OK 16, SampleCount 4, min 500000", got)
	}
	// A later compaction gives the same result as the late merge.
	must(t, st.Compact15m(ctx, "m1", now))
	again, err := st.ListBuckets(ctx, "m1", domain.Bucket15m, start15, end15)
	must(t, err)
	if len(again) != 1 || again[0].Sent != 17 || again[0].SampleCount != 4 {
		t.Errorf("15m after recompaction = %+v", again)
	}
	// A window with no 1m buckets gets no 15m bucket.
	must(t, st.Compact15m(ctx, "m1", now.Add(time.Hour)))
	got, err = st.ListBuckets(ctx, "m1", domain.Bucket15m, end15, end15.Add(2*time.Hour))
	must(t, err)
	if len(got) != 0 {
		t.Errorf("empty window compacted to %+v", got)
	}
}

// After a downtime longer than the 1m retention, the last windows before the
// stop were never compacted. The purge builds their 15m buckets first.
func casePurgeAfterLongDowntime(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	stop := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	for _, m := range []time.Duration{-16 * time.Minute, -2 * time.Minute, -time.Minute} {
		must(t, st.MergeRollup(ctx, bucket1m("m1", stop.Add(m), 1_000_000)))
	}
	// One window was compacted before the stop: the purge leaves it alone.
	done := stop.Add(-16 * time.Minute)
	must(t, st.Compact15m(ctx, "m1", done))
	must(t, st.MergeRollup(ctx, bucket1m("m1", done.Add(30*time.Second), 2_000_000))) // also lands in its 15m bucket
	now := stop.Add(40 * 24 * time.Hour)
	must(t, st.PurgeRetention(ctx, now))
	ones, err := st.ListBuckets(ctx, "m1", domain.Bucket1m, stop.Add(-time.Hour), now)
	must(t, err)
	if len(ones) != 0 {
		t.Errorf("1m buckets left = %+v", ones)
	}
	fifteens, err := st.ListBuckets(ctx, "m1", domain.Bucket15m, stop.Add(-time.Hour), now)
	must(t, err)
	if len(fifteens) != 2 {
		t.Fatalf("15m buckets = %+v, want 2", fifteens)
	}
	if fifteens[0].OK != 2 || fifteens[0].SampleCount != 2 {
		t.Errorf("compacted window = %+v, want OK 2, SampleCount 2", fifteens[0])
	}
	if fifteens[1].OK != 2 || fifteens[1].Sent != 4 || fifteens[1].SampleCount != 2 {
		t.Errorf("window built by the purge = %+v, want OK 2, Sent 4, SampleCount 2", fifteens[1])
	}
	sameTime(t, "window start", fifteens[1].Start, stop.Add(-15*time.Minute))
}

// The hourly purge builds the 15m bucket of a window 2 minutes after its end. It
// must keep that bucket whole later, while the 1m buckets of the window go one
// by one at the age of 30 days.
func casePurgeBuildsWholeWindows(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	seedMonitor(t, st, "m2")
	for i := range 15 {
		must(t, st.MergeRollup(ctx, bucket1m("m1", base.Add(time.Duration(i)*time.Minute), 1_000_000)))
	}
	must(t, st.MergeRollup(ctx, bucket1m("m2", base, 1_000_000)))
	for _, c := range []struct {
		after time.Duration
		want  int64
	}{
		{17*time.Minute - time.Second, 0}, // a late result can still come
		{17 * time.Minute, 15},
		{domain.Bucket1mRetain, 15},
		{domain.Bucket1mRetain + 7*time.Minute, 15},
		{domain.Bucket1mRetain + 14*time.Minute, 15},
		{domain.Bucket1mRetain + time.Hour, 15},
	} {
		must(t, st.PurgeRetention(ctx, base.Add(c.after)))
		for id, want := range map[domain.MonitorID]int64{"m1": c.want, "m2": min(c.want, 1)} {
			list, err := st.ListBuckets(ctx, id, domain.Bucket15m, base.Add(-time.Hour), base.Add(2*time.Hour))
			must(t, err)
			var got int64
			for _, b := range list {
				got += b.SampleCount
			}
			if got != want || len(list) > 1 {
				t.Errorf("%s, %s after the start of the window: %d samples in %d buckets, want %d", id, c.after, got, len(list), want)
			}
		}
	}
}

// A replayed observation must not count twice in the rollups.
func caseApplyObservationOnce(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	o := obsAt("o1", "m1", base.Add(10*time.Second))
	o.RTTsNs = []int64{2_000_000}
	for i, want := range []bool{true, false} {
		got, err := st.ApplyObservation(ctx, o)
		must(t, err)
		if got != want {
			t.Errorf("call %d: inserted = %v, want %v", i, got, want)
		}
	}
	s, e := rollup.Align1m(o.FinishedAt)
	list, err := st.ListBuckets(ctx, "m1", domain.Bucket1m, s, e)
	must(t, err)
	if len(list) != 1 || list[0].SampleCount != 1 || list[0].OK != 1 {
		t.Fatalf("buckets = %+v, want one sample", list)
	}
	obs, err := st.ListObservations(ctx, "m1", 10)
	must(t, err)
	if len(obs) != 1 {
		t.Errorf("observations = %v", obsIDs(obs))
	}
	// When the 15m window is already compacted, a new observation lands there too.
	must(t, st.Compact15m(ctx, "m1", s))
	apply(t, st, obsAt("o2", "m1", base.Add(30*time.Second)))
	s15, e15 := rollup.Align15m(s)
	w, err := st.ListBuckets(ctx, "m1", domain.Bucket15m, s15, e15)
	must(t, err)
	if len(w) != 1 || w[0].SampleCount != 2 {
		t.Errorf("15m = %+v, want SampleCount 2", w)
	}
	// A check that netwatch could not run is stored, but the target lost nothing.
	o4 := obsAt("o4", "m1", base.Add(40*time.Second))
	o4.Outcome, o4.OK, o4.CollectorSelf = domain.OutcomeError, 0, true
	if got, err := st.ApplyObservation(ctx, o4); err != nil || !got {
		t.Fatalf("o4: inserted = %v, err = %v", got, err)
	}
	for _, kind := range []domain.BucketKind{domain.Bucket1m, domain.Bucket15m} {
		got, err := st.ListBuckets(ctx, "m1", kind, s15, e15)
		must(t, err)
		if len(got) != 1 || got[0].SampleCount != 2 || got[0].Lost != 0 {
			t.Errorf("%s = %+v, want SampleCount 2 and no loss", kind, got)
		}
	}
}

func caseTokens(t *testing.T, st fullStore) {
	must(t, st.PutToken(ctx, domain.APIToken{ID: "t2", Name: "two", Role: domain.RoleViewer, Hash: "h2", CreatedAt: base}))
	must(t, st.PutToken(ctx, domain.APIToken{ID: "t1", Name: "one", Role: domain.RoleAdmin, Hash: "h1", CreatedAt: base}))
	must(t, st.PutToken(ctx, domain.APIToken{ID: "t3", Name: "three", Role: domain.RoleOperator, Hash: "h3", CreatedAt: base.Add(-500 * time.Millisecond)}))
	list, err := st.ListTokens(ctx)
	must(t, err)
	var ids []string
	for _, tk := range list {
		ids = append(ids, tk.ID)
	}
	if !reflect.DeepEqual(ids, []string{"t3", "t1", "t2"}) {
		t.Fatalf("token order = %v, want oldest first, then id", ids)
	}
	tk, err := st.GetTokenByHash(ctx, "h1")
	must(t, err)
	if tk.ID != "t1" || tk.Name != "one" || tk.Role != domain.RoleAdmin || tk.RevokedAt != nil || tk.LastUsed != nil {
		t.Errorf("token = %+v", tk)
	}
	used := base.In(zone).Add(time.Hour + time.Microsecond)
	must(t, st.TouchToken(ctx, "t1", used))
	must(t, st.RevokeToken(ctx, "t1"))
	tk, err = st.GetTokenByHash(ctx, "h1")
	must(t, err)
	if tk.LastUsed == nil || tk.RevokedAt == nil {
		t.Fatalf("token after touch and revoke = %+v", tk)
	}
	sameTime(t, "last_used_at", *tk.LastUsed, used)
	if err := st.RevokeToken(ctx, "t1"); err == nil {
		t.Error("second revoke: want an error")
	}
	if err := st.RevokeToken(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("revoke of a missing token: %v, want ErrNotFound", err)
	}
	if _, err := st.GetTokenByHash(ctx, "nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing hash err = %v, want sql.ErrNoRows", err)
	}
	if err := st.PutToken(ctx, domain.APIToken{ID: "t9", Name: "dup", Role: domain.RoleViewer, Hash: "h2", CreatedAt: base}); err == nil {
		t.Error("a second token with the same hash: want an error")
	}
}

func caseIncidents(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	seedMonitor(t, st, "m2")
	open := func(id string, mon domain.MonitorID, at time.Time) {
		t.Helper()
		must(t, st.OpenIncident(ctx, domain.Incident{ID: id, MonitorID: mon, OpenedAt: at, State: domain.StateDown, Message: "down", DedupKey: "k-" + id}))
	}
	open("i1", "m1", base.In(zone))
	open("i2", "m1", base.Add(time.Second))
	open("i3", "m2", base.Add(500*time.Millisecond))
	inc, err := st.FindOpenIncident(ctx, "m1")
	must(t, err)
	if inc.ID != "i2" || inc.State != domain.StateDown || inc.DedupKey != "k-i2" || inc.Message != "down" || inc.ResolvedAt != nil {
		t.Errorf("open incident = %+v", inc)
	}
	sameTime(t, "opened_at", inc.OpenedAt, base.Add(time.Second))
	resolved := base.Add(time.Minute)
	must(t, st.ResolveIncident(ctx, "i2", resolved))
	must(t, st.ResolveIncident(ctx, "i2", resolved.Add(time.Hour))) // no change once resolved
	inc, err = st.FindOpenIncident(ctx, "m1")
	must(t, err)
	if inc.ID != "i1" {
		t.Errorf("open incident after resolve = %s, want i1", inc.ID)
	}
	hist, err := st.ListIncidents(ctx, "m1", 0)
	must(t, err)
	if len(hist) != 2 || hist[0].ID != "i2" || hist[1].ID != "i1" || hist[0].ResolvedAt == nil {
		t.Fatalf("history = %+v", hist)
	}
	sameTime(t, "resolved_at", *hist[0].ResolvedAt, resolved)
	if hist, _ := st.ListIncidents(ctx, "m1", 1); len(hist) != 1 {
		t.Errorf("limit 1 = %d incidents", len(hist))
	}
	if _, err := st.FindOpenIncident(ctx, "m3"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("no open incident err = %v, want sql.ErrNoRows", err)
	}
}

func caseNotifyChannels(t *testing.T, st fullStore) {
	// Byte order puts upper case and "_" before lower case. A natural-language
	// collation would give _ops, alpha, Alpha, beta.
	for i, name := range []string{"beta", "Alpha", "_ops", "alpha"} {
		ch := domain.NotifyChannel{ID: "c" + string(rune('1'+i)), Name: name, Type: "webhook", Enabled: i%2 == 0, CreatedAt: base.In(zone)}
		if name == "beta" {
			ch.Params = map[string]string{"url": "https://example.net/hook"}
		}
		must(t, st.UpsertNotifyChannel(ctx, ch))
	}
	list, err := st.ListNotifyChannels(ctx)
	must(t, err)
	var names []string
	for _, ch := range list {
		names = append(names, ch.Name)
	}
	if !reflect.DeepEqual(names, []string{"Alpha", "_ops", "alpha", "beta"}) {
		t.Fatalf("channel order = %q, want byte order", names)
	}
	ch, err := st.GetNotifyChannel(ctx, "c1")
	must(t, err)
	if ch.Name != "beta" || ch.Type != "webhook" || !ch.Enabled || ch.Params["url"] != "https://example.net/hook" {
		t.Errorf("channel = %+v", ch)
	}
	sameTime(t, "channel created_at", ch.CreatedAt, base)
	ch, err = st.GetNotifyChannel(ctx, "c2")
	must(t, err)
	if ch.Enabled || len(ch.Params) != 0 {
		t.Errorf("channel without params = %+v", ch)
	}
	if _, err := st.GetNotifyChannel(ctx, "nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing channel err = %v, want sql.ErrNoRows", err)
	}
}

func caseOutbox(t *testing.T, st fullStore) {
	enq := func(id string, next time.Time, delivered *time.Time) {
		t.Helper()
		must(t, st.EnqueueOutbox(ctx, domain.NotifyOutboxItem{ID: id, ChannelID: "c1", IncidentID: "i1", Payload: "{}",
			NextAttempt: next, DeliveredAt: delivered, CreatedAt: base}))
	}
	enq("a", base.Add(500*time.Millisecond), nil)
	enq("b", base.In(zone), nil)
	enq("c", base.Add(2*time.Second), nil)
	enq("d", base.Add(-time.Second), new(base))
	enq("e", base.Add(-time.Second), nil)
	must(t, st.MarkOutboxDeadLetter(ctx, "e", base, "gave up"))
	// The dead letter counts as the last attempt.
	if n, err := st.Count(ctx, `SELECT attempts FROM notify_outbox WHERE id='e'`); err != nil || n != 1 {
		t.Errorf("attempts after dead letter = %d, %v; want 1", n, err)
	}
	due := func(now time.Time) []string {
		t.Helper()
		list, err := st.ListDueOutbox(ctx, now, 0)
		must(t, err)
		ids := []string{}
		for _, it := range list {
			ids = append(ids, it.ID)
		}
		return ids
	}
	if got := due(base.Add(250 * time.Millisecond)); !reflect.DeepEqual(got, []string{"b"}) {
		t.Errorf("due at +250ms = %v, want [b]", got)
	}
	if got := due(base.Add(time.Second)); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Errorf("due at +1s = %v, want [b a]", got)
	}
	list, err := st.ListDueOutbox(ctx, base.Add(time.Second), 1)
	must(t, err)
	if len(list) != 1 || list[0].ID != "b" || list[0].Payload != "{}" || list[0].IncidentID != "i1" || list[0].DeliveredAt != nil {
		t.Errorf("limit 1 = %+v", list)
	} else {
		sameTime(t, "next_attempt", list[0].NextAttempt, base)
	}
	must(t, st.MarkOutboxRetry(ctx, "b", 1, base.Add(time.Hour), "boom"))
	must(t, st.MarkOutboxDelivered(ctx, "a", base.Add(time.Second)))
	if got := due(base.Add(3 * time.Second)); !reflect.DeepEqual(got, []string{"c"}) {
		t.Errorf("due at +3s = %v, want [c]", got)
	}
	list, err = st.ListDueOutbox(ctx, base.Add(2*time.Hour), 0)
	must(t, err)
	if len(list) != 2 || list[1].ID != "b" || list[1].Attempts != 1 || list[1].LastError != "boom" {
		t.Errorf("after retry = %+v", list)
	}
}

func caseStatusPages(t *testing.T, st fullStore) {
	for i, slug := range []string{"beta", "Zeta", "alpha"} {
		must(t, st.UpsertStatusPage(ctx, domain.StatusPage{ID: "p" + string(rune('1'+i)), Slug: slug, Title: "T " + slug,
			Public: i == 0, Branding: "b", IncidentNote: "n", MonitorIDs: []domain.MonitorID{"m2", "m1"}, CreatedAt: base, UpdatedAt: base}))
	}
	list, err := st.ListStatusPages(ctx)
	must(t, err)
	var slugs []string
	for _, sp := range list {
		slugs = append(slugs, sp.Slug)
	}
	if !reflect.DeepEqual(slugs, []string{"Zeta", "alpha", "beta"}) {
		t.Fatalf("slug order = %q, want byte order", slugs)
	}
	sp, err := st.GetStatusPageBySlug(ctx, "beta")
	must(t, err)
	if sp.ID != "p1" || !sp.Public || sp.Title != "T beta" || sp.Branding != "b" || sp.IncidentNote != "n" ||
		!reflect.DeepEqual(sp.MonitorIDs, []domain.MonitorID{"m2", "m1"}) {
		t.Errorf("page = %+v", sp)
	}
	sameTime(t, "page created_at", sp.CreatedAt, base)
	sp.Title, sp.MonitorIDs = "new", nil
	must(t, st.UpsertStatusPage(ctx, sp))
	sp, err = st.GetStatusPageBySlug(ctx, "beta")
	must(t, err)
	if sp.Title != "new" || len(sp.MonitorIDs) != 0 {
		t.Errorf("updated page = %+v", sp)
	}
	if err := st.UpsertStatusPage(ctx, domain.StatusPage{ID: "p9", Slug: "beta", Title: "dup"}); err == nil {
		t.Error("a second page with the same slug: want an error")
	}
	must(t, st.DeleteStatusPage(ctx, "p1"))
	if _, err := st.GetStatusPageBySlug(ctx, "beta"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("deleted page err = %v, want sql.ErrNoRows", err)
	}
}

func caseRootGroupMigrate(t *testing.T, st fullStore) {
	id1, err := st.EnsureRootGroup(ctx)
	must(t, err)
	id2, err := st.EnsureRootGroup(ctx)
	must(t, err)
	if id1 == "" || id1 != id2 {
		t.Errorf("root ids %q and %q, want one id", id1, id2)
	}
	must(t, st.Migrate(ctx))
	groups, err := st.ListGroups(ctx)
	must(t, err)
	if len(groups) != 1 || groups[0].Name != "root" || groups[0].IntervalNs != int64(domain.DefaultInterval) {
		t.Errorf("groups = %+v", groups)
	}
}
