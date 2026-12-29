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
