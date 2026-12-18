package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"netwatch/internal/domain"
)

func paramsJSON(m map[string]string) string {
	if m == nil {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func parseParams(s string) map[string]string {
	if s == "" || s == "null" {
		return nil
	}
	var m map[string]string
	_ = json.Unmarshal([]byte(s), &m)
	return m
}

func parseMonitorIDs(s string) []domain.MonitorID {
	var raw []string
	_ = json.Unmarshal([]byte(s), &raw)
	out := make([]domain.MonitorID, 0, len(raw))
	for _, id := range raw {
		out = append(out, domain.MonitorID(id))
	}
	return out
}

func monitorIDsJSON(ids []domain.MonitorID) string {
	raw := make([]string, len(ids))
	for i, id := range ids {
		raw[i] = string(id)
	}
	b, _ := json.Marshal(raw)
	return string(b)
}

// --- tokens ---

func (s *SQLite) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,role,hash,created_at,revoked_at,last_used_at FROM api_tokens ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.APIToken
	for rows.Next() {
		t, err := scanTokenSQLite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *SQLite) PutToken(ctx context.Context, t domain.APIToken) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens(id,name,role,hash,created_at,revoked_at,last_used_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, role=excluded.role, hash=excluded.hash,
revoked_at=excluded.revoked_at, last_used_at=excluded.last_used_at`,
		t.ID, t.Name, string(t.Role), t.Hash,
		t.CreatedAt.UTC().Format(time.RFC3339Nano), nullTime(t.RevokedAt), nullTime(t.LastUsed))
	return err
}

func (s *SQLite) GetTokenByHash(ctx context.Context, hash string) (domain.APIToken, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id,name,role,hash,created_at,revoked_at,last_used_at FROM api_tokens WHERE hash=?`, hash)
	return scanTokenSQLite(row)
}

func (s *SQLite) RevokeToken(ctx context.Context, id string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, now, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("token not found")
	}
	return nil
}

func (s *SQLite) TouchToken(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, at.UTC().Format(time.RFC3339Nano), id)
	return err
}

func scanTokenSQLite(row interface{ Scan(dest ...any) error }) (domain.APIToken, error) {
	var t domain.APIToken
	var role, created string
	var revoked, last sql.NullString
	if err := row.Scan(&t.ID, &t.Name, &role, &t.Hash, &created, &revoked, &last); err != nil {
		return t, err
	}
	t.Role = domain.Role(role)
	t.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	if revoked.Valid && revoked.String != "" {
		tm, _ := time.Parse(time.RFC3339Nano, revoked.String)
		t.RevokedAt = &tm
	}
	if last.Valid && last.String != "" {
		tm, _ := time.Parse(time.RFC3339Nano, last.String)
		t.LastUsed = &tm
	}
	return t, nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// --- incidents ---

func (s *SQLite) OpenIncident(ctx context.Context, inc domain.Incident) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO incidents(id,monitor_id,opened_at,resolved_at,state,message,dedup_key)
VALUES(?,?,?,?,?,?,?)`,
		inc.ID, string(inc.MonitorID), inc.OpenedAt.UTC().Format(time.RFC3339Nano), nullTime(inc.ResolvedAt),
		string(inc.State), inc.Message, inc.DedupKey)
	return err
}

func (s *SQLite) ResolveIncident(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE incidents SET resolved_at=? WHERE id=? AND resolved_at IS NULL`,
		at.UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *SQLite) ListOpenIncidents(ctx context.Context) ([]domain.Incident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,monitor_id,opened_at,resolved_at,state,message,dedup_key
FROM incidents WHERE resolved_at IS NULL ORDER BY opened_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIncidentsSQLite(rows)
}

func (s *SQLite) ListIncidents(ctx context.Context, monitorID domain.MonitorID, limit int) ([]domain.Incident, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,monitor_id,opened_at,resolved_at,state,message,dedup_key
FROM incidents WHERE monitor_id=? ORDER BY opened_at DESC LIMIT ?`, string(monitorID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIncidentsSQLite(rows)
}

func (s *SQLite) FindOpenIncident(ctx context.Context, monitorID domain.MonitorID) (domain.Incident, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id,monitor_id,opened_at,resolved_at,state,message,dedup_key
FROM incidents WHERE monitor_id=? AND resolved_at IS NULL ORDER BY opened_at DESC LIMIT 1`, string(monitorID))
	return scanIncidentSQLite(row)
}

func scanIncidentsSQLite(rows *sql.Rows) ([]domain.Incident, error) {
	var out []domain.Incident
	for rows.Next() {
		inc, err := scanIncidentSQLite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}

func scanIncidentSQLite(row interface{ Scan(dest ...any) error }) (domain.Incident, error) {
	var inc domain.Incident
	var mid, opened, state string
	var resolved sql.NullString
	if err := row.Scan(&inc.ID, &mid, &opened, &resolved, &state, &inc.Message, &inc.DedupKey); err != nil {
		return inc, err
	}
	inc.MonitorID = domain.MonitorID(mid)
	inc.OpenedAt, _ = time.Parse(time.RFC3339Nano, opened)
	inc.State = domain.CheckState(state)
	if resolved.Valid && resolved.String != "" {
		tm, _ := time.Parse(time.RFC3339Nano, resolved.String)
		inc.ResolvedAt = &tm
	}
	return inc, nil
}

// --- notify channels / outbox ---

func (s *SQLite) UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) error {
	en := 0
	if ch.Enabled {
		en = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO notify_channels(id,name,type,params,enabled,created_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, type=excluded.type, params=excluded.params, enabled=excluded.enabled`,
		ch.ID, ch.Name, ch.Type, paramsJSON(ch.Params), en, ch.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *SQLite) ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,type,params,enabled,created_at FROM notify_channels ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.NotifyChannel
	for rows.Next() {
		var ch domain.NotifyChannel
		var params string
		var en int
		var created string
		if err := rows.Scan(&ch.ID, &ch.Name, &ch.Type, &params, &en, &created); err != nil {
			return nil, err
		}
		ch.Params = parseParams(params)
		ch.Enabled = en != 0
		ch.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, ch)
	}
	return out, rows.Err()
}

func (s *SQLite) GetNotifyChannel(ctx context.Context, id string) (domain.NotifyChannel, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id,name,type,params,enabled,created_at FROM notify_channels WHERE id=?`, id)
	var ch domain.NotifyChannel
	var params, created string
	var en int
	if err := row.Scan(&ch.ID, &ch.Name, &ch.Type, &params, &en, &created); err != nil {
		return ch, err
	}
	ch.Params = parseParams(params)
	ch.Enabled = en != 0
	ch.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return ch, nil
}

func (s *SQLite) EnqueueOutbox(ctx context.Context, item domain.NotifyOutboxItem) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notify_outbox(id,channel_id,incident_id,payload,attempts,next_attempt,last_error,delivered_at,created_at)
VALUES(?,?,?,?,?,?,?,?,?)`,
		item.ID, item.ChannelID, item.IncidentID, item.Payload, item.Attempts,
		item.NextAttempt.UTC().Format(time.RFC3339Nano), item.LastError, nullTime(item.DeliveredAt),
		item.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *SQLite) ListDueOutbox(ctx context.Context, now time.Time, limit int) ([]domain.NotifyOutboxItem, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,channel_id,incident_id,payload,attempts,next_attempt,last_error,delivered_at,created_at
FROM notify_outbox WHERE delivered_at IS NULL AND (dead_lettered_at IS NULL OR dead_lettered_at='') AND next_attempt<=? ORDER BY next_attempt LIMIT ?`,
		now.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.NotifyOutboxItem
	for rows.Next() {
		item, err := scanOutboxSQLite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *SQLite) MarkOutboxDelivered(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_outbox SET delivered_at=? WHERE id=?`, at.UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *SQLite) MarkOutboxRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_outbox SET attempts=?, next_attempt=?, last_error=? WHERE id=?`,
		attempts, next.UTC().Format(time.RFC3339Nano), lastErr, id)
	return err
}

func (s *SQLite) MarkOutboxDeadLetter(ctx context.Context, id string, at time.Time, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_outbox SET dead_lettered_at=?, last_error=?, attempts=attempts WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), lastErr, id)
	return err
}

func scanOutboxSQLite(row interface{ Scan(dest ...any) error }) (domain.NotifyOutboxItem, error) {
	var item domain.NotifyOutboxItem
	var next, created string
	var delivered sql.NullString
	if err := row.Scan(&item.ID, &item.ChannelID, &item.IncidentID, &item.Payload, &item.Attempts, &next, &item.LastError, &delivered, &created); err != nil {
		return item, err
	}
	item.NextAttempt, _ = time.Parse(time.RFC3339Nano, next)
	item.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	if delivered.Valid && delivered.String != "" {
		tm, _ := time.Parse(time.RFC3339Nano, delivered.String)
		item.DeliveredAt = &tm
	}
	return item, nil
}

// --- status pages ---

func (s *SQLite) UpsertStatusPage(ctx context.Context, sp domain.StatusPage) error {
	pub := 0
	if sp.Public {
		pub = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO status_pages(id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET slug=excluded.slug, title=excluded.title, public=excluded.public,
branding=excluded.branding, incident_note=excluded.incident_note, monitor_ids=excluded.monitor_ids, updated_at=excluded.updated_at`,
		sp.ID, sp.Slug, sp.Title, pub, sp.Branding, sp.IncidentNote, monitorIDsJSON(sp.MonitorIDs),
		sp.CreatedAt.UTC().Format(time.RFC3339Nano), sp.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *SQLite) GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at
FROM status_pages WHERE slug=?`, slug)
	return scanStatusPageSQLite(row)
}

func (s *SQLite) ListStatusPages(ctx context.Context) ([]domain.StatusPage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at
FROM status_pages ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.StatusPage
	for rows.Next() {
		sp, err := scanStatusPageSQLite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

func (s *SQLite) DeleteStatusPage(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM status_pages WHERE id=?`, id)
	return err
}

func scanStatusPageSQLite(row interface{ Scan(dest ...any) error }) (domain.StatusPage, error) {
	var sp domain.StatusPage
	var pub int
	var mids, created, updated string
	if err := row.Scan(&sp.ID, &sp.Slug, &sp.Title, &pub, &sp.Branding, &sp.IncidentNote, &mids, &created, &updated); err != nil {
		return sp, err
	}
	sp.Public = pub != 0
	sp.MonitorIDs = parseMonitorIDs(mids)
	sp.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	sp.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return sp, nil
}

// ClearExpiredMaintenance clears maintenance_until when past now; returns affected monitor IDs.
func (s *SQLite) ClearExpiredMaintenance(ctx context.Context, now time.Time) ([]domain.MonitorID, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM monitors WHERE maintenance_until IS NOT NULL AND maintenance_until<>'' AND maintenance_until<?`,
		now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	var ids []domain.MonitorID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, domain.MonitorID(id))
	}
	_ = rows.Close()
	if len(ids) == 0 {
		return nil, nil
	}
	_, err = s.db.ExecContext(ctx, `UPDATE monitors SET maintenance_until=NULL, updated_at=? WHERE maintenance_until IS NOT NULL AND maintenance_until<>'' AND maintenance_until<?`,
		now.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano))
	return ids, err
}
