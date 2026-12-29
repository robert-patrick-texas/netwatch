package store_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

// TestUpgradeFrom010 opens a database that 0.1.0 made. The upgrade keeps its
// rows, and gives a monitor that is paused or in maintenance its exclusion.
func TestUpgradeFrom010(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "old.db")
		upgradeFrom010(t, "sqlite", path, func() (fullStore, error) { return store.OpenSQLite(path) })
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("NETWATCH_TEST_PG_DSN")
		if dsn == "" {
			t.Skip("NETWATCH_TEST_PG_DSN not set")
		}
		connStr := pgTestDatabase(t, dsn)
		upgradeFrom010(t, "pgx", connStr, func() (fullStore, error) { return store.OpenPostgres(ctx, connStr) })
	})
}

func upgradeFrom010(t *testing.T, driver, dsn string, open func() (fullStore, error)) {
	schema := map[string]string{"sqlite": "testdata/schema-0.1.0-sqlite.sql", "pgx": "testdata/schema-0.1.0-postgres.sql"}[driver]
	ddl, err := os.ReadFile(schema)
	must(t, err)
	raw, err := sql.Open(driver, dsn)
	must(t, err)
	defer raw.Close()
	run := func(q string) {
		t.Helper()
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%v: %s", err, q)
		}
	}
	monitor := func(id, paused, maintenance, updated string) {
		t.Helper()
		run(`INSERT INTO monitors VALUES ('` + id + `','e1','g1','null','` + id + `','icmp','null',0,0,1,3,2,` + paused + `,` + maintenance +
			`,'null','2026-06-01T09:00:00.000000000Z','` + updated + `')`)
	}
	run(string(ddl))
	run(`INSERT INTO hosts VALUES ('h1','host','null','2026-06-01T09:00:00.000000000Z','2026-06-01T09:00:00.000000000Z')`)
	run(`INSERT INTO endpoints VALUES ('e1','h1','ep','192.0.2.1','any','2026-06-01T09:00:00.000000000Z','2026-06-01T09:00:00.000000000Z')`)
	run(`INSERT INTO groups VALUES ('g1',NULL,'root',60000000000,'null')`)
	monitor("plain", "FALSE", "NULL", "2026-06-01T09:00:00.000000000Z")
	monitor("paused", "TRUE", "NULL", "2026-06-01T12:05:30.000000000Z")
	monitor("maint", "FALSE", "'2026-06-01T13:00:00.000000000Z'", "2026-06-01T12:10:00.000000000Z")
	monitor("moved", "FALSE", "'2026-06-01T13:00:00.000000000Z'", "2026-06-01T12:10:00.000000000Z")
	run(`INSERT INTO observations VALUES ('o1','plain','2026-06-01T12:00:00.000000000Z','2026-06-01T12:00:00.000000000Z','2026-06-01T12:00:00.000000000Z',
5,'ok','',1,1,0,0,'[7]',3,0,'',FALSE)`)

	// A crash of 0.1.0 left an incident of a healthy monitor open.
	for id, state := range map[string]string{"plain": "healthy", "paused": "down"} {
		run(`INSERT INTO alert_state VALUES ('` + id + `','` + state + `',0,2,'ok','2026-06-01T12:00:00.000000000Z','2026-06-01T12:00:00.000000000Z')`)
		run(`INSERT INTO incidents VALUES ('i-` + id + `','` + id + `','2026-06-01T10:00:00.000000000Z',NULL,'down','','k')`)
	}

	for round := range 2 { // the second open adds nothing
		st, err := open()
		must(t, err)
		wantExclusions(t, st, "plain")
		wantExclusions(t, st, "paused", "pause 5.5 open")
		wantExclusions(t, st, "maint", "maintenance 10 60")
		mons, err := st.ListMonitors(ctx)
		must(t, err)
		obs, err := st.ListObservations(ctx, "plain", 0)
		must(t, err)
		if len(mons) != 4 || len(obs) != 1 || obs[0].JitterNs != 3 || !reflect.DeepEqual(obs[0].RTTsNs, []int64{7}) {
			t.Fatalf("round %d: monitors = %+v, observations = %+v", round, mons, obs)
		}
		ended, err := st.ListIncidents(ctx, "plain", 0)
		must(t, err)
		if len(ended) != 1 || ended[0].ResolvedAt == nil || !ended[0].ResolvedAt.Equal(base) {
			t.Errorf("round %d: incident of a healthy monitor = %+v, want its end at the last check", round, ended)
		}
		if inc, err := st.FindOpenIncident(ctx, "paused"); err != nil || inc.ID != "i-paused" {
			t.Errorf("round %d: incident of a monitor that is down = %+v, %v; want it open", round, inc, err)
		}
		must(t, st.Close())
	}

	// After a rollback, 0.1.0 changed the monitors at 12:30 and kept no history.
	run(`UPDATE monitors SET updated_at='2026-06-01T12:30:00.000000000Z' WHERE id<>'plain'`)
	run(`UPDATE monitors SET paused=FALSE WHERE id='paused'`)
	run(`UPDATE monitors SET maintenance_until=NULL WHERE id='maint'`)
	run(`UPDATE monitors SET maintenance_until='2026-06-01T12:40:00.000000000Z' WHERE id='moved'`)
	for range 2 {
		st, err := open()
		must(t, err)
		wantExclusions(t, st, "paused", "pause 5.5 30")
		wantExclusions(t, st, "maint", "maintenance 10 30")
		wantExclusions(t, st, "moved", "maintenance 10 30", "maintenance 30 40")
		must(t, st.Close())
		// The last window ran out and was cleared: the next open keeps its end.
		run(`UPDATE monitors SET maintenance_until=NULL, updated_at='2026-06-01T12:50:00.000000000Z' WHERE id='moved'`)
	}
}

// Each connection of the pool has the settings, not only the first one. The
// path is a file name, also when it holds characters that a URI reserves.
func TestSQLiteSettings(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a b%41?x=1#c")
	must(t, os.Mkdir(dir, 0o700))
	path := filepath.Join(dir, "t.db")
	s, err := store.OpenSQLite(path)
	must(t, err)
	defer s.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	s.DB().SetMaxOpenConns(3)
	for range 3 {
		c, err := s.DB().Conn(ctx)
		must(t, err)
		defer c.Close()
		for pragma, want := range map[string]string{"busy_timeout": "5000", "journal_mode": "wal", "synchronous": "2"} {
			var got string
			must(t, c.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got))
			if got != want {
				t.Errorf("%s = %s, want %s", pragma, got, want)
			}
		}
	}
}

// The hourly purge finds the old observations through an index. Each bad result
// looks for the notices of its incident, and nothing ever deletes old notices.
func TestLargeTablesAreReadThroughAnIndex(t *testing.T) {
	s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "t.db"))
	must(t, err)
	defer s.Close()
	for q, index := range map[string]string{
		`DELETE FROM observations WHERE finished_at < 'x'`:  "idx_obs_finished",
		`SELECT 1 FROM notify_outbox WHERE incident_id='x'`: "idx_outbox_incident",
	} {
		var id, parent, unused int
		var plan string
		must(t, s.DB().QueryRow(`EXPLAIN QUERY PLAN `+q).Scan(&id, &parent, &unused, &plan))
		if !strings.Contains(plan, index) {
			t.Errorf("plan = %q, want %s", plan, index)
		}
	}
}

// TestDatabaseFileIsPrivate uses a directory that others can enter. The database
// holds passwords.
func TestDatabaseFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.db")
	open := func() *store.SQLite {
		s, err := store.OpenSQLite(path)
		must(t, err)
		return s
	}
	private := func(what string) {
		t.Helper()
		for _, end := range []string{"", "-wal", "-shm"} {
			fi, err := os.Stat(path + end)
			must(t, err)
			if m := fi.Mode().Perm(); m&0o027 != 0 || m&0o600 != 0o600 {
				t.Errorf("%s: mode of t.db%s = %o", what, end, m)
			}
		}
	}
	s := open()
	private("a new database")

	// One of an older version, whose daemon was killed.
	old := filepath.Join(dir, "old")
	must(t, os.Mkdir(old, 0o755))
	for _, end := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(path + end)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(old, "t.db"+end), b, 0o644))
	}
	must(t, s.Close())
	path = filepath.Join(old, "t.db")
	s = open()
	private("an old database")
	must(t, s.Close())
	must(t, os.Chmod(path, 0o600)) // stricter than ours: leave it
	must(t, open().Close())
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v %v, want 600", fi.Mode(), err)
	}
}

// TestUnreadableTimeStopsNothing has a page and a channel with a time after the
// year 9999, which an admin could store.
func TestUnreadableTimeStopsNothing(t *testing.T) {
	s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "t.db"))
	must(t, err)
	defer s.Close()
	seedMonitor(t, s, "m1")
	must(t, s.UpsertStatusPage(ctx, domain.StatusPage{ID: "p1", Slug: "one", Title: "T", MonitorIDs: []domain.MonitorID{"m1"}}))
	must(t, s.UpsertNotifyChannel(ctx, domain.NotifyChannel{ID: "c1", Name: "c", Type: "webhook"}))
	for _, table := range []string{"status_pages", "notify_channels"} {
		must(t, s.Exec(ctx, `UPDATE `+table+` SET created_at='10000-01-01T00:59:59.000000000Z'`))
	}
	if chs, err := s.ListNotifyChannels(ctx); err != nil || len(chs) != 1 || !chs[0].CreatedAt.IsZero() {
		t.Errorf("channels = %+v, %v; want one with no time", chs, err)
	}
	must(t, s.DeleteMonitor(ctx, "m1")) // reads every page
}
