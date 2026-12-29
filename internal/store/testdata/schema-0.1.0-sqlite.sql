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
PRAGMA user_version = 1;
