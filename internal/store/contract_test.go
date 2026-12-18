package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
	"netwatch/internal/store"
)

type rollupStore interface {
	store.Store
	MergeRollup(context.Context, domain.LatencyBucket) error
	ListBuckets(context.Context, domain.MonitorID, domain.BucketKind, time.Time, time.Time) ([]domain.LatencyBucket, error)
	PurgeRetention(context.Context, time.Time) error
}

func TestStoreContract_SQLite(t *testing.T) {
	dir := t.TempDir()
	s, err := store.OpenSQLite(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	runStoreContract(t, s)
}

func TestStoreContract_Postgres(t *testing.T) {
	dsn := os.Getenv("NETWATCH_TEST_PG")
	if dsn == "" {
		dsn = "postgres://netwatch:netwatch@127.0.0.1:5432/netwatch?sslmode=disable"
	}
	s, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, tbl := range []string{"observations", "latency_buckets", "alert_state", "monitors", "endpoints", "hosts", "groups"} {
		if err := s.ExecSQL(ctx, "TRUNCATE "+tbl+" CASCADE"); err != nil {
			t.Fatal(err)
		}
	}
	runStoreContract(t, s)
}

func runStoreContract(t *testing.T, st rollupStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	root := domain.Group{ID: "root", Name: "root", IntervalNs: int64(time.Minute)}
	if err := st.UpsertGroup(ctx, root); err != nil {
		t.Fatal(err)
	}
	h := domain.Host{ID: "h1", Name: "h", CreatedAt: now, UpdatedAt: now}
	if err := st.UpsertHost(ctx, h); err != nil {
		t.Fatal(err)
	}
	ep := domain.Endpoint{ID: "e1", HostID: "h1", Name: "e", Target: "127.0.0.1", IPFamily: domain.IPAny, CreatedAt: now, UpdatedAt: now}
	if err := st.UpsertEndpoint(ctx, ep); err != nil {
		t.Fatal(err)
	}
	m := domain.Monitor{
		ID: "m1", EndpointID: "e1", PrimaryGroup: "root", Name: "m", Type: domain.CheckICMP,
		SpreadN: 1, FailThreshold: 3, RecoverThreshold: 2, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.UpsertMonitor(ctx, m); err != nil {
		t.Fatal(err)
	}
	obs := domain.Observation{
		ID: "o1", MonitorID: "m1", ScheduledAt: now, StartedAt: now, FinishedAt: now,
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1, RTTsNs: []int64{1_000_000},
	}
	if err := st.ApplyObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListObservations(ctx, "m1", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	stt := domain.ApplyObservation(domain.AlertState{}, obs, 3, 2)
	if err := st.PutAlertState(ctx, stt); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetAlertState(ctx, "m1")
	if err != nil || got.State != domain.StateHealthy {
		t.Fatalf("%+v err=%v", got, err)
	}

	start, end := rollup.Align1m(now)
	b := rollup.FromObservation("m1", start, end, obs)
	if err := st.MergeRollup(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := st.MergeRollup(ctx, b); err != nil {
		t.Fatal(err)
	}
	buckets, err := st.ListBuckets(ctx, "m1", domain.Bucket1m, start.Add(-time.Minute), end.Add(time.Minute))
	if err != nil || len(buckets) != 1 {
		t.Fatalf("buckets=%v err=%v", buckets, err)
	}
	if buckets[0].OK != 2 || buckets[0].SampleCount != 2 {
		t.Fatalf("merged %+v", buckets[0])
	}
	if buckets[0].MinRTTNs != 1_000_000 || buckets[0].MaxRTTNs != 1_000_000 {
		t.Fatalf("extrema %+v", buckets[0])
	}

	// Retention: cut everything older than now (zero retain via far-future "now").
	oldObs := domain.Observation{
		ID: "old", MonitorID: "m1", ScheduledAt: now.Add(-30 * 24 * time.Hour),
		StartedAt: now.Add(-30 * 24 * time.Hour), FinishedAt: now.Add(-30 * 24 * time.Hour),
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1,
	}
	if err := st.ApplyObservation(ctx, oldObs); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeRetention(ctx, now); err != nil {
		t.Fatal(err)
	}
	list, err = st.ListObservations(ctx, "m1", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range list {
		if o.ID == "old" {
			t.Fatal("old observation not purged")
		}
	}
}
