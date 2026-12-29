package store

import (
	"context"
	"fmt"
	"time"
)

// schema makes the tables of a new database. A column that a released version
// did not have also goes in addedColumns.
const schema = `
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
  interval_ns BIGINT, timeout_ns BIGINT, spread_n INTEGER,
  fail_threshold INTEGER, recover_threshold INTEGER,
  paused BOOLEAN, maintenance_until TIMESTAMPTZ, tags TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS observations (
  id TEXT PRIMARY KEY, monitor_id TEXT NOT NULL, scheduled_at TIMESTAMPTZ, started_at TIMESTAMPTZ, finished_at TIMESTAMPTZ,
  elapsed_ns BIGINT, outcome TEXT, message TEXT,
  sent INTEGER, ok INTEGER, timeouts INTEGER, never_attempted INTEGER,
  rtts_ns TEXT, jitter_ns BIGINT, http_status INTEGER, resolved_ip TEXT, collector_self BOOLEAN
);
CREATE INDEX IF NOT EXISTS idx_obs_monitor_time ON observations(monitor_id, finished_at DESC);
CREATE INDEX IF NOT EXISTS idx_obs_finished ON observations(finished_at);
CREATE TABLE IF NOT EXISTS monitor_exclusions (
  monitor_id TEXT NOT NULL, kind TEXT NOT NULL, start_at TIMESTAMPTZ NOT NULL, end_at TIMESTAMPTZ,
  PRIMARY KEY (monitor_id, kind, start_at)
);
CREATE TABLE IF NOT EXISTS alert_state (
  monitor_id TEXT PRIMARY KEY, state TEXT, consecutive_fail INTEGER, consecutive_ok INTEGER,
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
  attempts INTEGER, next_attempt TIMESTAMPTZ, last_error TEXT, delivered_at TIMESTAMPTZ, created_at TIMESTAMPTZ,
  dead_lettered_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_outbox_due ON notify_outbox(delivered_at, next_attempt);
CREATE INDEX IF NOT EXISTS idx_outbox_incident ON notify_outbox(incident_id);
CREATE TABLE IF NOT EXISTS status_pages (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, title TEXT NOT NULL, public BOOLEAN,
  branding TEXT, incident_note TEXT, monitor_ids TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
);
`

// addedColumns are the columns that came after a table's first version.
var addedColumns = []struct{ table, col, decl string }{
	{"observations", "jitter_ns", "BIGINT DEFAULT 0"},
	{"notify_outbox", "dead_lettered_at", "TIMESTAMPTZ"},
}

// migrateLimit is long: an upgrade can build an index over a large table.
const migrateLimit = time.Hour

// Migrate brings the schema and the rows of an older version up to date. It
// changes nothing in a database that is up to date.
func (s *sqlStore) Migrate(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, migrateLimit)
	defer cancel()
	if _, err := s.c.exec(ctx, schema); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	for _, a := range addedColumns {
		if err := s.c.d.addColumn(ctx, s.c, a.table, a.col, a.decl); err != nil {
			return fmt.Errorf("add %s.%s: %w", a.table, a.col, err)
		}
	}
	return s.longTx(ctx, func(ctx context.Context, c conn) error {
		if err := c.d.upgradeData(ctx, c); err != nil {
			return err
		}
		if err := matchExclusions(ctx, c); err != nil {
			return err
		}
		return endStaleIncidents(ctx, c)
	})
}

// endStaleIncidents ends each open incident of a healthy monitor, at its last
// check. 0.1.0 stored the state first and ended the incident in a second step,
// which a crash could skip. Such an incident would hide the next outage: people
// count as told of an incident that is open.
func endStaleIncidents(ctx context.Context, c conn) error {
	_, err := c.exec(ctx, `UPDATE incidents SET resolved_at=(SELECT last_at FROM alert_state WHERE monitor_id=incidents.monitor_id)
WHERE resolved_at IS NULL AND EXISTS (SELECT 1 FROM alert_state WHERE monitor_id=incidents.monitor_id AND state='healthy')`)
	if err != nil {
		return fmt.Errorf("incidents: %w", err)
	}
	return nil
}
