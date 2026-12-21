package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"netwatch/internal/domain"
)

// SQLite implements Store.
type SQLite struct {
	db *sql.DB
	// rollMu serializes the read-merge-write of latency buckets.
	rollMu sync.Mutex
}

// sqlTimeFormat is the text form of every time the SQLite backend stores.
// The width is fixed, so text order is time order, as in PostgreSQL.
// RFC3339Nano drops trailing zeros: "12:00:00.5Z" then sorts before "12:00:00Z".
const sqlTimeFormat = "2006-01-02T15:04:05.000000000Z07:00"

// sqliteSchemaVersion is kept in PRAGMA user_version.
// Version 1 rewrote the stored times in sqlTimeFormat.
const sqliteSchemaVersion = 1

// sqliteTimeColumns lists every column that holds a time as text.
var sqliteTimeColumns = []struct {
	table string
	cols  []string
}{
	{"hosts", []string{"created_at", "updated_at"}},
	{"endpoints", []string{"created_at", "updated_at"}},
	{"monitors", []string{"maintenance_until", "created_at", "updated_at"}},
	{"observations", []string{"scheduled_at", "started_at", "finished_at"}},
	{"alert_state", []string{"last_at", "updated_at"}},
	{"latency_buckets", []string{"start_at", "end_at"}},
	{"api_tokens", []string{"created_at", "revoked_at", "last_used_at"}},
	{"incidents", []string{"opened_at", "resolved_at"}},
	{"notify_channels", []string{"created_at"}},
	{"notify_outbox", []string{"next_attempt", "delivered_at", "created_at", "dead_lettered_at"}},
	{"status_pages", []string{"created_at", "updated_at"}},
}

func OpenSQLite(path string) (*SQLite, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &SQLite{db: db}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite pragmas: %w", err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLite) Close() error { return s.db.Close() }

func (s *SQLite) Migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS hosts (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, tags TEXT, created_at TEXT, updated_at TEXT
);
CREATE TABLE IF NOT EXISTS endpoints (
  id TEXT PRIMARY KEY, host_id TEXT NOT NULL, name TEXT, target TEXT NOT NULL,
  ip_family TEXT, created_at TEXT, updated_at TEXT
);
CREATE TABLE IF NOT EXISTS groups (
  id TEXT PRIMARY KEY, parent_id TEXT, name TEXT NOT NULL, interval_ns INTEGER, tags TEXT
);
CREATE TABLE IF NOT EXISTS monitors (
  id TEXT PRIMARY KEY, endpoint_id TEXT NOT NULL, primary_group_id TEXT NOT NULL,
  display_groups TEXT, name TEXT NOT NULL, type TEXT NOT NULL, params TEXT,
  interval_ns INTEGER, timeout_ns INTEGER, spread_n INTEGER,
  fail_threshold INTEGER, recover_threshold INTEGER,
  paused INTEGER, maintenance_until TEXT, tags TEXT, created_at TEXT, updated_at TEXT
);
CREATE TABLE IF NOT EXISTS observations (
  id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, scheduled_at TEXT, started_at TEXT, finished_at TEXT,
  elapsed_ns INTEGER, outcome TEXT, message TEXT,
  sent INTEGER, ok INTEGER, timeouts INTEGER, never_attempted INTEGER,
  rtts_ns TEXT, jitter_ns INTEGER, http_status INTEGER, resolved_ip TEXT, collector_self INTEGER
);
CREATE INDEX IF NOT EXISTS idx_obs_monitor_time ON observations(monitor_id, finished_at DESC);
CREATE TABLE IF NOT EXISTS alert_state (
  monitor_id TEXT PRIMARY KEY, state TEXT, consecutive_fail INTEGER, consecutive_ok INTEGER,
  last_outcome TEXT, last_at TEXT, updated_at TEXT
);
CREATE TABLE IF NOT EXISTS latency_buckets (
  monitor_id TEXT NOT NULL, kind TEXT NOT NULL, start_at TEXT NOT NULL, end_at TEXT NOT NULL,
  sent INTEGER, ok INTEGER, lost INTEGER, sum_rtt_ns INTEGER, min_rtt_ns INTEGER, max_rtt_ns INTEGER,
  hist TEXT, sample_count INTEGER,
  PRIMARY KEY (monitor_id, kind, start_at)
);
CREATE INDEX IF NOT EXISTS idx_buckets_kind_start ON latency_buckets(kind, start_at);
CREATE TABLE IF NOT EXISTS api_tokens (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, role TEXT NOT NULL, hash TEXT NOT NULL UNIQUE,
  created_at TEXT, revoked_at TEXT, last_used_at TEXT
);
CREATE TABLE IF NOT EXISTS incidents (
  id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, opened_at TEXT, resolved_at TEXT,
  state TEXT, message TEXT, dedup_key TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_incidents_open ON incidents(monitor_id, resolved_at);
CREATE TABLE IF NOT EXISTS notify_channels (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, params TEXT,
  enabled INTEGER, created_at TEXT
);
CREATE TABLE IF NOT EXISTS notify_outbox (
  id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, incident_id TEXT, payload TEXT,
  attempts INTEGER, next_attempt TEXT, last_error TEXT, delivered_at TEXT, created_at TEXT,
  dead_lettered_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_outbox_due ON notify_outbox(delivered_at, next_attempt);
CREATE TABLE IF NOT EXISTS status_pages (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, title TEXT NOT NULL, public INTEGER,
  branding TEXT, incident_note TEXT, monitor_ids TEXT, created_at TEXT, updated_at TEXT
);
`)
	if err != nil {
		return err
	}
	// Additive columns for databases made by older versions.
	if err := s.addColumnIfMissing(ctx, "observations", "jitter_ns", "INTEGER DEFAULT 0"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing(ctx, "notify_outbox", "dead_lettered_at", "TEXT"); err != nil {
		return err
	}
	return s.migrateTimes(ctx)
}

func (s *SQLite) addColumnIfMissing(ctx context.Context, table, col, decl string) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&n); err != nil {
		return fmt.Errorf("sqlite: inspect %s: %w", table, err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col+` `+decl); err != nil {
		return fmt.Errorf("sqlite: add %s.%s: %w", table, col, err)
	}
	return nil
}

// migrateTimes rewrites times stored by older versions (RFC3339Nano, which drops
// trailing zeros) in sqlTimeFormat, once, then records the schema version.
func (s *SQLite) migrateTimes(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return fmt.Errorf("sqlite: read user_version: %w", err)
	}
	if v >= sqliteSchemaVersion {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, tc := range sqliteTimeColumns {
		for _, c := range tc.cols {
			// "2006-01-02T15:04:05Z" (20 chars) up to 8 fraction digits (29 chars).
			q := `UPDATE ` + tc.table + ` SET ` + c + ` = CASE WHEN substr(` + c + `,20,1)='.'
 THEN substr(` + c + `,1,20) || substr(substr(` + c + `,21,length(` + c + `)-21) || '000000000',1,9) || 'Z'
 ELSE substr(` + c + `,1,19) || '.000000000Z' END
WHERE length(` + c + `) BETWEEN 20 AND 29 AND substr(` + c + `,-1)='Z' AND substr(` + c + `,11,1)='T'`
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("sqlite: migrate %s.%s: %w", tc.table, c, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, sqliteSchemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func tagsJSON(tags []string) string {
	b, _ := json.Marshal(tags)
	return string(b)
}

func parseTags(s string) []string {
	if s == "" || s == "null" {
		return nil
	}
	var t []string
	_ = json.Unmarshal([]byte(s), &t)
	return t
}

func (s *SQLite) UpsertHost(ctx context.Context, h domain.Host) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO hosts(id,name,tags,created_at,updated_at) VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, tags=excluded.tags, updated_at=excluded.updated_at`,
		string(h.ID), h.Name, tagsJSON(h.Tags), h.CreatedAt.UTC().Format(sqlTimeFormat), h.UpdatedAt.UTC().Format(sqlTimeFormat))
	return err
}

func (s *SQLite) UpsertEndpoint(ctx context.Context, e domain.Endpoint) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO endpoints(id,host_id,name,target,ip_family,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, target=excluded.target, ip_family=excluded.ip_family, updated_at=excluded.updated_at`,
		string(e.ID), string(e.HostID), e.Name, e.Target, string(e.IPFamily),
		e.CreatedAt.UTC().Format(sqlTimeFormat), e.UpdatedAt.UTC().Format(sqlTimeFormat))
	return err
}

func (s *SQLite) UpsertGroup(ctx context.Context, g domain.Group) error {
	var parent any
	if g.ParentID != nil {
		parent = string(*g.ParentID)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO groups(id,parent_id,name,interval_ns,tags) VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET parent_id=excluded.parent_id, name=excluded.name, interval_ns=excluded.interval_ns, tags=excluded.tags`,
		string(g.ID), parent, g.Name, g.IntervalNs, tagsJSON(g.Tags))
	return err
}

func (s *SQLite) UpsertMonitor(ctx context.Context, m domain.Monitor) error {
	params, _ := json.Marshal(m.Params)
	dg, _ := json.Marshal(m.DisplayGroups)
	var maint any
	if m.MaintenanceUntil != nil {
		maint = m.MaintenanceUntil.UTC().Format(sqlTimeFormat)
	}
	paused := 0
	if m.Paused {
		paused = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO monitors(
id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,
fail_threshold,recover_threshold,paused,maintenance_until,tags,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
endpoint_id=excluded.endpoint_id, primary_group_id=excluded.primary_group_id, display_groups=excluded.display_groups,
name=excluded.name, type=excluded.type, params=excluded.params, interval_ns=excluded.interval_ns,
timeout_ns=excluded.timeout_ns, spread_n=excluded.spread_n, fail_threshold=excluded.fail_threshold,
recover_threshold=excluded.recover_threshold, paused=excluded.paused, maintenance_until=excluded.maintenance_until,
tags=excluded.tags, updated_at=excluded.updated_at`,
		string(m.ID), string(m.EndpointID), string(m.PrimaryGroup), string(dg), m.Name, string(m.Type), string(params),
		m.IntervalNs, m.TimeoutNs, m.SpreadN, m.FailThreshold, m.RecoverThreshold, paused, maint, tagsJSON(m.Tags),
		m.CreatedAt.UTC().Format(sqlTimeFormat), m.UpdatedAt.UTC().Format(sqlTimeFormat))
	return err
}

func scanMonitor(row interface {
	Scan(dest ...any) error
}) (domain.Monitor, error) {
	var m domain.Monitor
	var id, eid, gid, dg, name, typ, params, maint, tags, created, updated string
	var interval, timeout int64
	var spread, failTh, recoverTh, paused int
	err := row.Scan(&id, &eid, &gid, &dg, &name, &typ, &params, &interval, &timeout, &spread, &failTh, &recoverTh, &paused, &maint, &tags, &created, &updated)
	if err != nil {
		return m, err
	}
	m.ID = domain.MonitorID(id)
	m.EndpointID = domain.EndpointID(eid)
	m.PrimaryGroup = domain.GroupID(gid)
	_ = json.Unmarshal([]byte(dg), &m.DisplayGroups)
	m.Name = name
	m.Type = domain.CheckType(typ)
	_ = json.Unmarshal([]byte(params), &m.Params)
	m.IntervalNs = interval
	m.TimeoutNs = timeout
	m.SpreadN = spread
	m.FailThreshold = failTh
	m.RecoverThreshold = recoverTh
	m.Paused = paused != 0
	m.Tags = parseTags(tags)
	m.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	m.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	if maint != "" {
		t, err := time.Parse(time.RFC3339Nano, maint)
		if err == nil {
			m.MaintenanceUntil = &t
		}
	}
	return m, nil
}

func (s *SQLite) GetMonitor(ctx context.Context, id domain.MonitorID) (domain.Monitor, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,fail_threshold,recover_threshold,paused,COALESCE(maintenance_until,''),tags,created_at,updated_at FROM monitors WHERE id=?`, string(id))
	return scanMonitor(row)
}

func (s *SQLite) ListMonitors(ctx context.Context) ([]domain.Monitor, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,fail_threshold,recover_threshold,paused,COALESCE(maintenance_until,''),tags,created_at,updated_at FROM monitors ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *SQLite) ListGroups(ctx context.Context) ([]domain.Group, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,parent_id,name,interval_ns,tags FROM groups ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Group
	for rows.Next() {
		var g domain.Group
		var id, name, tags string
		var parent sql.NullString
		var interval sql.NullInt64
		if err := rows.Scan(&id, &parent, &name, &interval, &tags); err != nil {
			return nil, err
		}
		g.ID = domain.GroupID(id)
		g.Name = name
		g.Tags = parseTags(tags)
		if parent.Valid && parent.String != "" {
			pid := domain.GroupID(parent.String)
			g.ParentID = &pid
		}
		if interval.Valid {
			g.IntervalNs = interval.Int64
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *SQLite) ListEndpoints(ctx context.Context) ([]domain.Endpoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,host_id,name,target,ip_family,created_at,updated_at FROM endpoints ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Endpoint
	for rows.Next() {
		var e domain.Endpoint
		var id, hid, name, target, fam, created, updated string
		if err := rows.Scan(&id, &hid, &name, &target, &fam, &created, &updated); err != nil {
			return nil, err
		}
		e.ID = domain.EndpointID(id)
		e.HostID = domain.HostID(hid)
		e.Name = name
		e.Target = target
		e.IPFamily = domain.IPFamily(fam)
		e.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		e.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLite) ListHosts(ctx context.Context) ([]domain.Host, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,tags,created_at,updated_at FROM hosts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Host
	for rows.Next() {
		var h domain.Host
		var id, name, tags, created, updated string
		if err := rows.Scan(&id, &name, &tags, &created, &updated); err != nil {
			return nil, err
		}
		h.ID = domain.HostID(id)
		h.Name = name
		h.Tags = parseTags(tags)
		h.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		h.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *SQLite) GetEndpoint(ctx context.Context, id domain.EndpointID) (domain.Endpoint, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id,host_id,name,target,ip_family,created_at,updated_at FROM endpoints WHERE id=?`, string(id))
	var e domain.Endpoint
	var eid, hid, name, target, fam, created, updated string
	if err := row.Scan(&eid, &hid, &name, &target, &fam, &created, &updated); err != nil {
		return e, err
	}
	e.ID = domain.EndpointID(eid)
	e.HostID = domain.HostID(hid)
	e.Name = name
	e.Target = target
	e.IPFamily = domain.IPFamily(fam)
	e.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	e.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return e, nil
}

func (s *SQLite) ApplyObservation(ctx context.Context, obs domain.Observation) error {
	_, err := insertObservationSQLite(ctx, s.db, obs)
	return err
}

// insertObservationSQLite inserts obs and reports whether it was new.
func insertObservationSQLite(ctx context.Context, q queryer, obs domain.Observation) (bool, error) {
	rtts, _ := json.Marshal(obs.RTTsNs)
	cs := 0
	if obs.CollectorSelf {
		cs = 1
	}
	res, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO observations(
id,monitor_id,scheduled_at,started_at,finished_at,elapsed_ns,outcome,message,sent,ok,timeouts,never_attempted,rtts_ns,jitter_ns,http_status,resolved_ip,collector_self)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		string(obs.ID), string(obs.MonitorID),
		obs.ScheduledAt.UTC().Format(sqlTimeFormat),
		obs.StartedAt.UTC().Format(sqlTimeFormat),
		obs.FinishedAt.UTC().Format(sqlTimeFormat),
		obs.ElapsedNs, string(obs.Outcome), obs.Message,
		obs.Sent, obs.OK, obs.Timeouts, obs.NeverAttempted, string(rtts), obs.JitterNs,
		obs.HTTPStatus, obs.ResolvedIP, cs)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQLite) ListObservations(ctx context.Context, monitorID domain.MonitorID, limit int) ([]domain.Observation, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,monitor_id,scheduled_at,started_at,finished_at,elapsed_ns,outcome,message,sent,ok,timeouts,never_attempted,rtts_ns,COALESCE(jitter_ns,0),http_status,resolved_ip,collector_self
FROM observations WHERE monitor_id=? ORDER BY finished_at DESC, id DESC LIMIT ?`, string(monitorID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Observation
	for rows.Next() {
		var o domain.Observation
		var id, mid, sched, start, fin, outcome, msg, rtts, rip string
		var elapsed, jitter int64
		var sent, okc, timeouts, never, httpSt, cs int
		if err := rows.Scan(&id, &mid, &sched, &start, &fin, &elapsed, &outcome, &msg, &sent, &okc, &timeouts, &never, &rtts, &jitter, &httpSt, &rip, &cs); err != nil {
			return nil, err
		}
		o.ID = domain.ObservationID(id)
		o.MonitorID = domain.MonitorID(mid)
		o.ScheduledAt, _ = time.Parse(time.RFC3339Nano, sched)
		o.StartedAt, _ = time.Parse(time.RFC3339Nano, start)
		o.FinishedAt, _ = time.Parse(time.RFC3339Nano, fin)
		o.ElapsedNs = elapsed
		o.Outcome = domain.Outcome(outcome)
		o.Message = msg
		o.Sent, o.OK, o.Timeouts, o.NeverAttempted = sent, okc, timeouts, never
		_ = json.Unmarshal([]byte(rtts), &o.RTTsNs)
		o.JitterNs = jitter
		o.HTTPStatus = httpSt
		o.ResolvedIP = rip
		o.CollectorSelf = cs != 0
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *SQLite) GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error) {
	row := s.db.QueryRowContext(ctx, `SELECT monitor_id,state,consecutive_fail,consecutive_ok,last_outcome,last_at,updated_at FROM alert_state WHERE monitor_id=?`, string(id))
	var st domain.AlertState
	var mid, state, lastOut, lastAt, updated string
	var cf, co int
	err := row.Scan(&mid, &state, &cf, &co, &lastOut, &lastAt, &updated)
	if err == sql.ErrNoRows {
		return domain.AlertState{MonitorID: id, State: domain.StateUnknown}, nil
	}
	if err != nil {
		return st, err
	}
	st.MonitorID = domain.MonitorID(mid)
	st.State = domain.CheckState(state)
	st.ConsecutiveFail = cf
	st.ConsecutiveOK = co
	st.LastOutcome = domain.Outcome(lastOut)
	st.LastAt, _ = time.Parse(time.RFC3339Nano, lastAt)
	st.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return st, nil
}

func (s *SQLite) PutAlertState(ctx context.Context, st domain.AlertState) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO alert_state(monitor_id,state,consecutive_fail,consecutive_ok,last_outcome,last_at,updated_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(monitor_id) DO UPDATE SET state=excluded.state, consecutive_fail=excluded.consecutive_fail,
consecutive_ok=excluded.consecutive_ok, last_outcome=excluded.last_outcome, last_at=excluded.last_at, updated_at=excluded.updated_at`,
		string(st.MonitorID), string(st.State), st.ConsecutiveFail, st.ConsecutiveOK, string(st.LastOutcome),
		st.LastAt.UTC().Format(sqlTimeFormat), st.UpdatedAt.UTC().Format(sqlTimeFormat))
	return err
}

func (s *SQLite) SetPaused(ctx context.Context, id domain.MonitorID, paused bool) error {
	v := 0
	if paused {
		v = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE monitors SET paused=?, updated_at=? WHERE id=?`, v, time.Now().UTC().Format(sqlTimeFormat), string(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("monitor %s not found", id)
	}
	return nil
}

func (s *SQLite) SetMaintenance(ctx context.Context, id domain.MonitorID, until *time.Time) error {
	now := time.Now().UTC().Format(sqlTimeFormat)
	var res sql.Result
	var err error
	if until == nil {
		res, err = s.db.ExecContext(ctx, `UPDATE monitors SET maintenance_until=NULL, updated_at=? WHERE id=?`, now, string(id))
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE monitors SET maintenance_until=?, updated_at=? WHERE id=?`,
			until.UTC().Format(sqlTimeFormat), now, string(id))
	}
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("monitor %s not found", id)
	}
	return nil
}

// EnsureRootGroup creates a default root group if missing.
func (s *SQLite) EnsureRootGroup(ctx context.Context) (domain.GroupID, error) {
	groups, err := s.ListGroups(ctx)
	if err != nil {
		return "", err
	}
	for _, g := range groups {
		if g.Name == "root" && g.ParentID == nil {
			return g.ID, nil
		}
	}
	id := domain.GroupID(domain.NewID())
	g := domain.Group{ID: id, Name: "root", IntervalNs: int64(domain.DefaultInterval)}
	return id, s.UpsertGroup(ctx, g)
}
