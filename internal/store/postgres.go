package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
)

// Postgres implements Store with the same behavior as SQLite.
type Postgres struct {
	db *sql.DB
	// rollMu serializes the read-merge-write of latency buckets in this process.
	rollMu sync.Mutex
}

// OpenPostgres opens a PostgreSQL database (e.g. postgres://netwatch:netwatch@127.0.0.1:5432/netwatch?sslmode=disable).
func OpenPostgres(dsn string) (*Postgres, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	p := &Postgres{db: db}
	if err := p.Migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return p, nil
}

func (p *Postgres) Close() error { return p.db.Close() }

func (p *Postgres) Migrate(ctx context.Context) error {
	_, err := p.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS hosts (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, tags TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS endpoints (
  id TEXT PRIMARY KEY, host_id TEXT NOT NULL, name TEXT, target TEXT NOT NULL,
  ip_family TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS groups (
  id TEXT PRIMARY KEY, parent_id TEXT, name TEXT NOT NULL, interval_ns BIGINT, tags TEXT
);
CREATE TABLE IF NOT EXISTS monitors (
  id TEXT PRIMARY KEY, endpoint_id TEXT NOT NULL, primary_group_id TEXT NOT NULL,
  display_groups TEXT, name TEXT NOT NULL, type TEXT NOT NULL, params TEXT,
  interval_ns BIGINT, timeout_ns BIGINT, spread_n INT,
  fail_threshold INT, recover_threshold INT,
  paused BOOLEAN, maintenance_until TIMESTAMPTZ, tags TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS observations (
  id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, scheduled_at TIMESTAMPTZ, started_at TIMESTAMPTZ, finished_at TIMESTAMPTZ,
  elapsed_ns BIGINT, outcome TEXT, message TEXT,
  sent INT, ok INT, timeouts INT, never_attempted INT,
  rtts_ns TEXT, jitter_ns BIGINT, http_status INT, resolved_ip TEXT, collector_self BOOLEAN
);
CREATE INDEX IF NOT EXISTS idx_obs_monitor_time ON observations(monitor_id, finished_at DESC);
CREATE TABLE IF NOT EXISTS alert_state (
  monitor_id TEXT PRIMARY KEY, state TEXT, consecutive_fail INT, consecutive_ok INT,
  last_outcome TEXT, last_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS latency_buckets (
  monitor_id TEXT NOT NULL, kind TEXT NOT NULL, start_at TIMESTAMPTZ NOT NULL, end_at TIMESTAMPTZ NOT NULL,
  sent BIGINT, ok BIGINT, lost BIGINT, sum_rtt_ns BIGINT, min_rtt_ns BIGINT, max_rtt_ns BIGINT,
  hist TEXT, sample_count BIGINT,
  PRIMARY KEY (monitor_id, kind, start_at)
);
CREATE INDEX IF NOT EXISTS idx_buckets_kind_start ON latency_buckets(kind, start_at);
CREATE TABLE IF NOT EXISTS api_tokens (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, role TEXT NOT NULL, hash TEXT NOT NULL UNIQUE,
  created_at TIMESTAMPTZ, revoked_at TIMESTAMPTZ, last_used_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS incidents (
  id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, opened_at TIMESTAMPTZ, resolved_at TIMESTAMPTZ,
  state TEXT, message TEXT, dedup_key TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_incidents_open ON incidents(monitor_id, resolved_at);
CREATE TABLE IF NOT EXISTS notify_channels (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, params TEXT,
  enabled BOOLEAN, created_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS notify_outbox (
  id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, incident_id TEXT, payload TEXT,
  attempts INT, next_attempt TIMESTAMPTZ, last_error TEXT, delivered_at TIMESTAMPTZ, created_at TIMESTAMPTZ,
  dead_lettered_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_outbox_due ON notify_outbox(delivered_at, next_attempt);
CREATE TABLE IF NOT EXISTS status_pages (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, title TEXT NOT NULL, public BOOLEAN,
  branding TEXT, incident_note TEXT, monitor_ids TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
`)
	if err != nil {
		return err
	}
	_, _ = p.db.ExecContext(ctx, `ALTER TABLE notify_outbox ADD COLUMN IF NOT EXISTS dead_lettered_at TIMESTAMPTZ`)
	return nil
}

func (p *Postgres) UpsertHost(ctx context.Context, h domain.Host) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO hosts(id,name,tags,created_at,updated_at) VALUES($1,$2,$3,$4,$5)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name, tags=EXCLUDED.tags, updated_at=EXCLUDED.updated_at`,
		string(h.ID), h.Name, tagsJSON(h.Tags), h.CreatedAt.UTC(), h.UpdatedAt.UTC())
	return err
}

func (p *Postgres) UpsertEndpoint(ctx context.Context, e domain.Endpoint) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO endpoints(id,host_id,name,target,ip_family,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name, target=EXCLUDED.target, ip_family=EXCLUDED.ip_family, updated_at=EXCLUDED.updated_at`,
		string(e.ID), string(e.HostID), e.Name, e.Target, string(e.IPFamily), e.CreatedAt.UTC(), e.UpdatedAt.UTC())
	return err
}

func (p *Postgres) UpsertGroup(ctx context.Context, g domain.Group) error {
	var parent any
	if g.ParentID != nil {
		parent = string(*g.ParentID)
	}
	_, err := p.db.ExecContext(ctx, `INSERT INTO groups(id,parent_id,name,interval_ns,tags) VALUES($1,$2,$3,$4,$5)
ON CONFLICT(id) DO UPDATE SET parent_id=EXCLUDED.parent_id, name=EXCLUDED.name, interval_ns=EXCLUDED.interval_ns, tags=EXCLUDED.tags`,
		string(g.ID), parent, g.Name, g.IntervalNs, tagsJSON(g.Tags))
	return err
}

func (p *Postgres) UpsertMonitor(ctx context.Context, m domain.Monitor) error {
	params, _ := json.Marshal(m.Params)
	dg, _ := json.Marshal(m.DisplayGroups)
	var maint any
	if m.MaintenanceUntil != nil {
		maint = m.MaintenanceUntil.UTC()
	}
	_, err := p.db.ExecContext(ctx, `INSERT INTO monitors(
id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,
fail_threshold,recover_threshold,paused,maintenance_until,tags,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
ON CONFLICT(id) DO UPDATE SET
endpoint_id=EXCLUDED.endpoint_id, primary_group_id=EXCLUDED.primary_group_id, display_groups=EXCLUDED.display_groups,
name=EXCLUDED.name, type=EXCLUDED.type, params=EXCLUDED.params, interval_ns=EXCLUDED.interval_ns,
timeout_ns=EXCLUDED.timeout_ns, spread_n=EXCLUDED.spread_n, fail_threshold=EXCLUDED.fail_threshold,
recover_threshold=EXCLUDED.recover_threshold, paused=EXCLUDED.paused, maintenance_until=EXCLUDED.maintenance_until,
tags=EXCLUDED.tags, updated_at=EXCLUDED.updated_at`,
		string(m.ID), string(m.EndpointID), string(m.PrimaryGroup), string(dg), m.Name, string(m.Type), string(params),
		m.IntervalNs, m.TimeoutNs, m.SpreadN, m.FailThreshold, m.RecoverThreshold, m.Paused, maint, tagsJSON(m.Tags),
		m.CreatedAt.UTC(), m.UpdatedAt.UTC())
	return err
}

func (p *Postgres) GetMonitor(ctx context.Context, id domain.MonitorID) (domain.Monitor, error) {
	row := p.db.QueryRowContext(ctx, `SELECT id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,fail_threshold,recover_threshold,paused,maintenance_until,tags,created_at,updated_at FROM monitors WHERE id=$1`, string(id))
	return scanMonitorPG(row)
}

func scanMonitorPG(row interface{ Scan(dest ...any) error }) (domain.Monitor, error) {
	var m domain.Monitor
	var id, eid, gid, dg, name, typ, params, tags string
	var interval, timeout int64
	var spread, failTh, recoverTh int
	var paused bool
	var maint sql.NullTime
	var created, updated time.Time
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
	m.IntervalNs, m.TimeoutNs = interval, timeout
	m.SpreadN, m.FailThreshold, m.RecoverThreshold = spread, failTh, recoverTh
	m.Paused = paused
	m.Tags = parseTags(tags)
	m.CreatedAt, m.UpdatedAt = created.UTC(), updated.UTC()
	if maint.Valid {
		t := maint.Time.UTC()
		m.MaintenanceUntil = &t
	}
	return m, nil
}

func (p *Postgres) ListMonitors(ctx context.Context) ([]domain.Monitor, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,fail_threshold,recover_threshold,paused,maintenance_until,tags,created_at,updated_at FROM monitors ORDER BY id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Monitor
	for rows.Next() {
		m, err := scanMonitorPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (p *Postgres) ListGroups(ctx context.Context) ([]domain.Group, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,parent_id,name,interval_ns,tags FROM groups ORDER BY id COLLATE "C"`)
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

func (p *Postgres) ListEndpoints(ctx context.Context) ([]domain.Endpoint, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,host_id,name,target,ip_family,created_at,updated_at FROM endpoints ORDER BY id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Endpoint
	for rows.Next() {
		var e domain.Endpoint
		var id, hid, name, target, fam string
		var created, updated time.Time
		if err := rows.Scan(&id, &hid, &name, &target, &fam, &created, &updated); err != nil {
			return nil, err
		}
		e.ID = domain.EndpointID(id)
		e.HostID = domain.HostID(hid)
		e.Name, e.Target, e.IPFamily = name, target, domain.IPFamily(fam)
		e.CreatedAt, e.UpdatedAt = created.UTC(), updated.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func (p *Postgres) ListHosts(ctx context.Context) ([]domain.Host, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,name,tags,created_at,updated_at FROM hosts ORDER BY id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Host
	for rows.Next() {
		var h domain.Host
		var id, name, tags string
		var created, updated time.Time
		if err := rows.Scan(&id, &name, &tags, &created, &updated); err != nil {
			return nil, err
		}
		h.ID = domain.HostID(id)
		h.Name = name
		h.Tags = parseTags(tags)
		h.CreatedAt, h.UpdatedAt = created.UTC(), updated.UTC()
		out = append(out, h)
	}
	return out, rows.Err()
}

func (p *Postgres) GetEndpoint(ctx context.Context, id domain.EndpointID) (domain.Endpoint, error) {
	row := p.db.QueryRowContext(ctx, `SELECT id,host_id,name,target,ip_family,created_at,updated_at FROM endpoints WHERE id=$1`, string(id))
	var e domain.Endpoint
	var eid, hid, name, target, fam string
	var created, updated time.Time
	if err := row.Scan(&eid, &hid, &name, &target, &fam, &created, &updated); err != nil {
		return e, err
	}
	e.ID = domain.EndpointID(eid)
	e.HostID = domain.HostID(hid)
	e.Name, e.Target, e.IPFamily = name, target, domain.IPFamily(fam)
	e.CreatedAt, e.UpdatedAt = created.UTC(), updated.UTC()
	return e, nil
}

func (p *Postgres) ApplyObservation(ctx context.Context, obs domain.Observation) error {
	_, err := insertObservationPG(ctx, p.db, obs)
	return err
}

// insertObservationPG inserts obs and reports whether it was new.
func insertObservationPG(ctx context.Context, q queryer, obs domain.Observation) (bool, error) {
	rtts, _ := json.Marshal(obs.RTTsNs)
	res, err := q.ExecContext(ctx, `INSERT INTO observations(
id,monitor_id,scheduled_at,started_at,finished_at,elapsed_ns,outcome,message,sent,ok,timeouts,never_attempted,rtts_ns,jitter_ns,http_status,resolved_ip,collector_self)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
ON CONFLICT(id) DO NOTHING`,
		string(obs.ID), string(obs.MonitorID),
		obs.ScheduledAt.UTC(), obs.StartedAt.UTC(), obs.FinishedAt.UTC(),
		obs.ElapsedNs, string(obs.Outcome), obs.Message,
		obs.Sent, obs.OK, obs.Timeouts, obs.NeverAttempted, string(rtts), obs.JitterNs,
		obs.HTTPStatus, obs.ResolvedIP, obs.CollectorSelf)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (p *Postgres) ListObservations(ctx context.Context, monitorID domain.MonitorID, limit int) ([]domain.Observation, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.db.QueryContext(ctx, `SELECT id,monitor_id,scheduled_at,started_at,finished_at,elapsed_ns,outcome,message,sent,ok,timeouts,never_attempted,rtts_ns,COALESCE(jitter_ns,0),http_status,resolved_ip,collector_self
FROM observations WHERE monitor_id=$1 ORDER BY finished_at DESC, id COLLATE "C" DESC LIMIT $2`, string(monitorID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Observation
	for rows.Next() {
		var o domain.Observation
		var id, mid, outcome, msg, rtts, rip string
		var sched, start, fin time.Time
		var elapsed, jitter int64
		var sent, okc, timeouts, never, httpSt int
		var cs bool
		if err := rows.Scan(&id, &mid, &sched, &start, &fin, &elapsed, &outcome, &msg, &sent, &okc, &timeouts, &never, &rtts, &jitter, &httpSt, &rip, &cs); err != nil {
			return nil, err
		}
		o.ID = domain.ObservationID(id)
		o.MonitorID = domain.MonitorID(mid)
		o.ScheduledAt, o.StartedAt, o.FinishedAt = sched.UTC(), start.UTC(), fin.UTC()
		o.ElapsedNs, o.JitterNs = elapsed, jitter
		o.Outcome = domain.Outcome(outcome)
		o.Message = msg
		o.Sent, o.OK, o.Timeouts, o.NeverAttempted = sent, okc, timeouts, never
		_ = json.Unmarshal([]byte(rtts), &o.RTTsNs)
		o.HTTPStatus = httpSt
		o.ResolvedIP = rip
		o.CollectorSelf = cs
		out = append(out, o)
	}
	return out, rows.Err()
}

func (p *Postgres) GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error) {
	row := p.db.QueryRowContext(ctx, `SELECT monitor_id,state,consecutive_fail,consecutive_ok,last_outcome,last_at,updated_at FROM alert_state WHERE monitor_id=$1`, string(id))
	var st domain.AlertState
	var mid, state, lastOut string
	var cf, co int
	var lastAt, updated time.Time
	err := row.Scan(&mid, &state, &cf, &co, &lastOut, &lastAt, &updated)
	if err == sql.ErrNoRows {
		return domain.AlertState{MonitorID: id, State: domain.StateUnknown}, nil
	}
	if err != nil {
		return st, err
	}
	st.MonitorID = domain.MonitorID(mid)
	st.State = domain.CheckState(state)
	st.ConsecutiveFail, st.ConsecutiveOK = cf, co
	st.LastOutcome = domain.Outcome(lastOut)
	st.LastAt, st.UpdatedAt = lastAt.UTC(), updated.UTC()
	return st, nil
}

func (p *Postgres) PutAlertState(ctx context.Context, st domain.AlertState) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO alert_state(monitor_id,state,consecutive_fail,consecutive_ok,last_outcome,last_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT(monitor_id) DO UPDATE SET state=EXCLUDED.state, consecutive_fail=EXCLUDED.consecutive_fail,
consecutive_ok=EXCLUDED.consecutive_ok, last_outcome=EXCLUDED.last_outcome, last_at=EXCLUDED.last_at, updated_at=EXCLUDED.updated_at`,
		string(st.MonitorID), string(st.State), st.ConsecutiveFail, st.ConsecutiveOK, string(st.LastOutcome),
		st.LastAt.UTC(), st.UpdatedAt.UTC())
	return err
}

func (p *Postgres) SetPaused(ctx context.Context, id domain.MonitorID, paused bool) error {
	res, err := p.db.ExecContext(ctx, `UPDATE monitors SET paused=$1, updated_at=$2 WHERE id=$3`, paused, time.Now().UTC(), string(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("monitor %s not found", id)
	}
	return nil
}

func (p *Postgres) SetMaintenance(ctx context.Context, id domain.MonitorID, until *time.Time) error {
	var v any
	if until != nil {
		v = until.UTC()
	}
	res, err := p.db.ExecContext(ctx, `UPDATE monitors SET maintenance_until=$1, updated_at=$2 WHERE id=$3`, v, time.Now().UTC(), string(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("monitor %s not found", id)
	}
	return nil
}

// MergeRollup adds b to the stored bucket with the same monitor, kind and start.
// For a 1m bucket whose 15m window is already compacted, it adds b to that
// 15m bucket too. Both writes are one transaction.
func (p *Postgres) MergeRollup(ctx context.Context, b domain.LatencyBucket) error {
	p.rollMu.Lock()
	defer p.rollMu.Unlock()
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := mergeWithWindowPG(ctx, tx, b); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyObservationRollup stores obs and, only when obs is new, merges b as
// MergeRollup does, in one transaction. It reports whether obs was new.
func (p *Postgres) ApplyObservationRollup(ctx context.Context, obs domain.Observation, b domain.LatencyBucket) (bool, error) {
	p.rollMu.Lock()
	defer p.rollMu.Unlock()
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := insertObservationPG(ctx, tx, obs)
	if err != nil || !inserted {
		return false, err
	}
	if err := mergeWithWindowPG(ctx, tx, b); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// mergeWithWindowPG merges b, and for a 1m bucket also its compacted 15m window.
func mergeWithWindowPG(ctx context.Context, q queryer, b domain.LatencyBucket) error {
	if err := mergeBucketPG(ctx, q, b, false); err != nil {
		return err
	}
	if b.Kind != domain.Bucket1m {
		return nil
	}
	delta := b
	delta.Kind = domain.Bucket15m
	delta.Start, delta.End = rollup.Align15m(b.Start)
	return mergeBucketPG(ctx, q, delta, true)
}

func mergeBucketPG(ctx context.Context, q queryer, b domain.LatencyBucket, onlyExisting bool) error {
	existing, err := getBucketPG(ctx, q, b.MonitorID, b.Kind, b.Start)
	switch {
	case err == nil:
		b = rollup.MergeBuckets(existing, b)
	case errors.Is(err, sql.ErrNoRows):
		if onlyExisting {
			return nil
		}
	default:
		return err
	}
	return putBucketPG(ctx, q, b)
}

func putBucketPG(ctx context.Context, q queryer, b domain.LatencyBucket) error {
	hist, _ := json.Marshal(b.Hist)
	_, err := q.ExecContext(ctx, `INSERT INTO latency_buckets(
monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT(monitor_id,kind,start_at) DO UPDATE SET
sent=EXCLUDED.sent, ok=EXCLUDED.ok, lost=EXCLUDED.lost, sum_rtt_ns=EXCLUDED.sum_rtt_ns,
min_rtt_ns=EXCLUDED.min_rtt_ns, max_rtt_ns=EXCLUDED.max_rtt_ns, hist=EXCLUDED.hist, sample_count=EXCLUDED.sample_count,
end_at=EXCLUDED.end_at`,
		string(b.MonitorID), string(b.Kind), b.Start.UTC(), b.End.UTC(),
		b.Sent, b.OK, b.Lost, b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs, string(hist), b.SampleCount)
	return err
}

func getBucketPG(ctx context.Context, q queryer, id domain.MonitorID, kind domain.BucketKind, start time.Time) (domain.LatencyBucket, error) {
	row := q.QueryRowContext(ctx, `SELECT monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count
FROM latency_buckets WHERE monitor_id=$1 AND kind=$2 AND start_at=$3`, string(id), string(kind), start.UTC())
	return scanBucketPG(row)
}

func scanBucketPG(row interface{ Scan(dest ...any) error }) (domain.LatencyBucket, error) {
	var b domain.LatencyBucket
	var mid, kind, hist string
	var start, end time.Time
	var sent, okc, lost, sum, min, max, samples int64
	if err := row.Scan(&mid, &kind, &start, &end, &sent, &okc, &lost, &sum, &min, &max, &hist, &samples); err != nil {
		return b, err
	}
	b.MonitorID = domain.MonitorID(mid)
	b.Kind = domain.BucketKind(kind)
	b.Start, b.End = start.UTC(), end.UTC()
	b.Sent, b.OK, b.Lost = sent, okc, lost
	b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs = sum, min, max
	b.SampleCount = samples
	_ = json.Unmarshal([]byte(hist), &b.Hist)
	return b, nil
}

// ListBuckets returns buckets for a monitor in [from, to).
func (p *Postgres) ListBuckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]domain.LatencyBucket, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count
FROM latency_buckets WHERE monitor_id=$1 AND kind=$2 AND start_at>=$3 AND start_at<$4 ORDER BY start_at`,
		string(id), string(kind), from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LatencyBucket
	for rows.Next() {
		b, err := scanBucketPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// PurgeRetention deletes old raw observations and buckets past retention windows.
// Before it deletes 1m buckets, it builds any missing 15m bucket from them.
func (p *Postgres) PurgeRetention(ctx context.Context, now time.Time) error {
	if _, err := p.db.ExecContext(ctx, `DELETE FROM observations WHERE finished_at < $1`, now.Add(-domain.RawRetention).UTC()); err != nil {
		return err
	}
	if err := p.compactBeforePurge(ctx, now.Add(-domain.Bucket1mRetain)); err != nil {
		return err
	}
	if _, err := p.db.ExecContext(ctx, `DELETE FROM latency_buckets WHERE kind=$1 AND start_at < $2`,
		string(domain.Bucket1m), now.Add(-domain.Bucket1mRetain).UTC()); err != nil {
		return err
	}
	_, err := p.db.ExecContext(ctx, `DELETE FROM latency_buckets WHERE kind=$1 AND start_at < $2`,
		string(domain.Bucket15m), now.Add(-domain.Bucket15mRetain).UTC())
	return err
}

// compactBeforePurge builds the missing 15m bucket of each window that has
// 1m buckets older than cut.
func (p *Postgres) compactBeforePurge(ctx context.Context, cut time.Time) error {
	rows, err := p.db.QueryContext(ctx, `SELECT DISTINCT monitor_id, start_at FROM latency_buckets WHERE kind=$1 AND start_at < $2`,
		string(domain.Bucket1m), cut.UTC())
	if err != nil {
		return err
	}
	var wins []window
	seen := map[window]bool{}
	for rows.Next() {
		var mid string
		var start time.Time
		if err := rows.Scan(&mid, &start); err != nil {
			_ = rows.Close()
			return err
		}
		w := window{domain.MonitorID(mid), alignStart15(start)}
		if !seen[w] {
			seen[w] = true
			wins = append(wins, w)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, w := range wins {
		_, err := getBucketPG(ctx, p.db, w.id, domain.Bucket15m, w.start)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := p.Compact15m(ctx, w.id, w.start); err != nil {
			return err
		}
	}
	return nil
}

// PutRollup overwrites a latency bucket (used by Compact15m so re-runs are idempotent).
func (p *Postgres) PutRollup(ctx context.Context, b domain.LatencyBucket) error {
	return putBucketPG(ctx, p.db, b)
}

// Compact15m rebuilds the 15m bucket from 1m children (overwrite, not merge — idempotent).
func (p *Postgres) Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error {
	p.rollMu.Lock()
	defer p.rollMu.Unlock()
	start, end := rollup.Align15m(t)
	ones, err := p.ListBuckets(ctx, id, domain.Bucket1m, start, end)
	if err != nil {
		return err
	}
	var merged domain.LatencyBucket
	merged.MonitorID = id
	merged.Kind = domain.Bucket15m
	merged.Start, merged.End = start, end
	for _, b := range ones {
		merged = rollup.MergeBuckets(merged, b)
	}
	if merged.SampleCount == 0 && merged.Sent == 0 {
		return nil
	}
	return p.PutRollup(ctx, merged)
}

// ExecSQL runs an arbitrary statement (tests / admin).
func (p *Postgres) ExecSQL(ctx context.Context, q string, args ...any) error {
	_, err := p.db.ExecContext(ctx, q, args...)
	return err
}

func (p *Postgres) EnsureRootGroup(ctx context.Context) (domain.GroupID, error) {
	groups, err := p.ListGroups(ctx)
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
	return id, p.UpsertGroup(ctx, g)
}
