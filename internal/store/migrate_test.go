package store_test

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/store"
)

// TestSQLiteUpgradeOldTimes opens a database written by an older version:
// times in RFC3339Nano, which drops trailing zeros, and two columns missing.
// The upgrade rewrites the times, so text order is time order again.
func TestSQLiteUpgradeOldTimes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE observations (
  id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, scheduled_at TEXT, started_at TEXT, finished_at TEXT,
  elapsed_ns INTEGER, outcome TEXT, message TEXT,
  sent INTEGER, ok INTEGER, timeouts INTEGER, never_attempted INTEGER,
  rtts_ns TEXT, http_status INTEGER, resolved_ip TEXT, collector_self INTEGER)`,
		`CREATE TABLE notify_outbox (
  id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, incident_id TEXT, payload TEXT,
  attempts INTEGER, next_attempt TEXT, last_error TEXT, delivered_at TEXT, created_at TEXT)`,
		`CREATE TABLE latency_buckets (
  monitor_id TEXT NOT NULL, kind TEXT NOT NULL, start_at TEXT NOT NULL, end_at TEXT NOT NULL,
  sent INTEGER, ok INTEGER, lost INTEGER, sum_rtt_ns INTEGER, min_rtt_ns INTEGER, max_rtt_ns INTEGER,
  hist TEXT, sample_count INTEGER, PRIMARY KEY (monitor_id, kind, start_at))`,
		`INSERT INTO observations VALUES
  ('o1','m1','2026-06-01T12:00:00Z','2026-06-01T12:00:00Z','2026-06-01T12:00:00Z',0,'ok','',1,1,0,0,'null',0,'',0),
  ('o2','m1','2026-06-01T12:00:00.5Z','2026-06-01T12:00:00.5Z','2026-06-01T12:00:00.5Z',0,'ok','',1,1,0,0,'null',0,'',0),
  ('o3','m1','2026-06-01T12:00:00.25Z','2026-06-01T12:00:00.25Z','2026-06-01T12:00:00.123456789Z',0,'ok','',1,1,0,0,'null',0,'',0)`,
		`INSERT INTO notify_outbox VALUES ('a','c1','i1','{}',0,'2026-06-01T12:00:00.5Z','',NULL,'2026-06-01T12:00:00Z')`,
		`INSERT INTO latency_buckets VALUES ('m1','1m','2026-06-01T12:01:00Z','2026-06-01T12:02:00Z',2,2,0,2000000,1000000,1000000,'null',1)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%v: %s", err, q)
		}
	}
	_ = raw.Close()

	for round := 0; round < 2; round++ { // the second open finds nothing to do
		s, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.ListObservations(ctx, "m1", 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := obsIDs(list); !reflect.DeepEqual(got, []string{"o2", "o3", "o1"}) {
			t.Fatalf("round %d: order = %v, want [o2 o3 o1]", round, got)
		}
		sameTime(t, "o3 finished_at", list[1].FinishedAt, base.Add(123456789*time.Nanosecond))
		due, err := s.ListDueOutbox(ctx, base.Add(time.Second), 0)
		if err != nil || len(due) != 1 {
			t.Fatalf("round %d: due = %v, err = %v", round, due, err)
		}
		if round == 0 {
			if err := s.MergeRollup(ctx, domain.LatencyBucket{MonitorID: "m1", Kind: domain.Bucket1m,
				Start: base.Add(time.Minute), End: base.Add(2 * time.Minute), Sent: 1, OK: 1, SampleCount: 1}); err != nil {
				t.Fatal(err)
			}
		}
		b, err := s.ListBuckets(ctx, "m1", domain.Bucket1m, base, base.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(b) != 1 || b[0].Sent != 3 || b[0].SampleCount != 2 {
			t.Fatalf("round %d: buckets = %+v, want one bucket with Sent 3", round, b)
		}
		_ = s.Close()
	}

	raw, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var v int
	var fin string
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Errorf("user_version = %d, err = %v, want 1", v, err)
	}
	if err := raw.QueryRow(`SELECT finished_at FROM observations WHERE id='o2'`).Scan(&fin); err != nil || fin != "2026-06-01T12:00:00.500000000Z" {
		t.Errorf("stored finished_at = %q, err = %v", fin, err)
	}
}
