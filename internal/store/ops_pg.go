package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"netwatch/internal/domain"
)

func (p *Postgres) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,name,role,hash,created_at,revoked_at,last_used_at FROM api_tokens ORDER BY created_at, id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.APIToken
	for rows.Next() {
		t, err := scanTokenPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (p *Postgres) PutToken(ctx context.Context, t domain.APIToken) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO api_tokens(id,name,role,hash,created_at,revoked_at,last_used_at)
VALUES($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name, role=EXCLUDED.role, hash=EXCLUDED.hash,
revoked_at=EXCLUDED.revoked_at, last_used_at=EXCLUDED.last_used_at`,
		t.ID, t.Name, string(t.Role), t.Hash, t.CreatedAt.UTC(), nullTimePG(t.RevokedAt), nullTimePG(t.LastUsed))
	return err
}

func (p *Postgres) GetTokenByHash(ctx context.Context, hash string) (domain.APIToken, error) {
	row := p.db.QueryRowContext(ctx, `SELECT id,name,role,hash,created_at,revoked_at,last_used_at FROM api_tokens WHERE hash=$1`, hash)
	return scanTokenPG(row)
}

func (p *Postgres) RevokeToken(ctx context.Context, id string) error {
	res, err := p.db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=$1 WHERE id=$2 AND revoked_at IS NULL`, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("token not found")
	}
	return nil
}

func (p *Postgres) TouchToken(ctx context.Context, id string, at time.Time) error {
	_, err := p.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=$1 WHERE id=$2`, at.UTC(), id)
	return err
}

func scanTokenPG(row interface{ Scan(dest ...any) error }) (domain.APIToken, error) {
	var t domain.APIToken
	var role string
	var created time.Time
	var revoked, last sql.NullTime
	if err := row.Scan(&t.ID, &t.Name, &role, &t.Hash, &created, &revoked, &last); err != nil {
		return t, err
	}
	t.Role = domain.Role(role)
	t.CreatedAt = created.UTC()
	if revoked.Valid {
		tm := revoked.Time.UTC()
		t.RevokedAt = &tm
	}
	if last.Valid {
		tm := last.Time.UTC()
		t.LastUsed = &tm
	}
	return t, nil
}

func nullTimePG(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

func (p *Postgres) OpenIncident(ctx context.Context, inc domain.Incident) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO incidents(id,monitor_id,opened_at,resolved_at,state,message,dedup_key)
VALUES($1,$2,$3,$4,$5,$6,$7)`,
		inc.ID, string(inc.MonitorID), inc.OpenedAt.UTC(), nullTimePG(inc.ResolvedAt),
		string(inc.State), inc.Message, inc.DedupKey)
	return err
}

func (p *Postgres) ResolveIncident(ctx context.Context, id string, at time.Time) error {
	_, err := p.db.ExecContext(ctx, `UPDATE incidents SET resolved_at=$1 WHERE id=$2 AND resolved_at IS NULL`, at.UTC(), id)
	return err
}

func (p *Postgres) ListOpenIncidents(ctx context.Context) ([]domain.Incident, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,monitor_id,opened_at,resolved_at,state,message,dedup_key
FROM incidents WHERE resolved_at IS NULL ORDER BY opened_at, id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIncidentsPG(rows)
}

func (p *Postgres) ListIncidents(ctx context.Context, monitorID domain.MonitorID, limit int) ([]domain.Incident, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.db.QueryContext(ctx, `SELECT id,monitor_id,opened_at,resolved_at,state,message,dedup_key
FROM incidents WHERE monitor_id=$1 ORDER BY opened_at DESC, id COLLATE "C" DESC LIMIT $2`, string(monitorID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIncidentsPG(rows)
}

func (p *Postgres) FindOpenIncident(ctx context.Context, monitorID domain.MonitorID) (domain.Incident, error) {
	row := p.db.QueryRowContext(ctx, `SELECT id,monitor_id,opened_at,resolved_at,state,message,dedup_key
FROM incidents WHERE monitor_id=$1 AND resolved_at IS NULL ORDER BY opened_at DESC, id COLLATE "C" DESC LIMIT 1`, string(monitorID))
	return scanIncidentPG(row)
}

func scanIncidentsPG(rows *sql.Rows) ([]domain.Incident, error) {
	var out []domain.Incident
	for rows.Next() {
		inc, err := scanIncidentPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}

func scanIncidentPG(row interface{ Scan(dest ...any) error }) (domain.Incident, error) {
	var inc domain.Incident
	var mid, state string
	var opened time.Time
	var resolved sql.NullTime
	if err := row.Scan(&inc.ID, &mid, &opened, &resolved, &state, &inc.Message, &inc.DedupKey); err != nil {
		return inc, err
	}
	inc.MonitorID = domain.MonitorID(mid)
	inc.OpenedAt = opened.UTC()
	inc.State = domain.CheckState(state)
	if resolved.Valid {
		tm := resolved.Time.UTC()
		inc.ResolvedAt = &tm
	}
	return inc, nil
}

func (p *Postgres) UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO notify_channels(id,name,type,params,enabled,created_at)
VALUES($1,$2,$3,$4,$5,$6)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name, type=EXCLUDED.type, params=EXCLUDED.params, enabled=EXCLUDED.enabled`,
		ch.ID, ch.Name, ch.Type, paramsJSON(ch.Params), ch.Enabled, ch.CreatedAt.UTC())
	return err
}

func (p *Postgres) ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,name,type,params,enabled,created_at FROM notify_channels ORDER BY name COLLATE "C", id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.NotifyChannel
	for rows.Next() {
		var ch domain.NotifyChannel
		var params string
		var created time.Time
		if err := rows.Scan(&ch.ID, &ch.Name, &ch.Type, &params, &ch.Enabled, &created); err != nil {
			return nil, err
		}
		ch.Params = parseParams(params)
		ch.CreatedAt = created.UTC()
		out = append(out, ch)
	}
	return out, rows.Err()
}

func (p *Postgres) GetNotifyChannel(ctx context.Context, id string) (domain.NotifyChannel, error) {
	row := p.db.QueryRowContext(ctx, `SELECT id,name,type,params,enabled,created_at FROM notify_channels WHERE id=$1`, id)
	var ch domain.NotifyChannel
	var params string
	var created time.Time
	if err := row.Scan(&ch.ID, &ch.Name, &ch.Type, &params, &ch.Enabled, &created); err != nil {
		return ch, err
	}
	ch.Params = parseParams(params)
	ch.CreatedAt = created.UTC()
	return ch, nil
}

func (p *Postgres) EnqueueOutbox(ctx context.Context, item domain.NotifyOutboxItem) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO notify_outbox(id,channel_id,incident_id,payload,attempts,next_attempt,last_error,delivered_at,created_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		item.ID, item.ChannelID, item.IncidentID, item.Payload, item.Attempts,
		item.NextAttempt.UTC(), item.LastError, nullTimePG(item.DeliveredAt), item.CreatedAt.UTC())
	return err
}

func (p *Postgres) ListDueOutbox(ctx context.Context, now time.Time, limit int) ([]domain.NotifyOutboxItem, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.db.QueryContext(ctx, `SELECT id,channel_id,incident_id,payload,attempts,next_attempt,last_error,delivered_at,created_at
FROM notify_outbox WHERE delivered_at IS NULL AND dead_lettered_at IS NULL AND next_attempt<=$1 ORDER BY next_attempt, id COLLATE "C" LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.NotifyOutboxItem
	for rows.Next() {
		item, err := scanOutboxPG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (p *Postgres) MarkOutboxDelivered(ctx context.Context, id string, at time.Time) error {
	_, err := p.db.ExecContext(ctx, `UPDATE notify_outbox SET delivered_at=$1 WHERE id=$2`, at.UTC(), id)
	return err
}

func (p *Postgres) MarkOutboxRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string) error {
	_, err := p.db.ExecContext(ctx, `UPDATE notify_outbox SET attempts=$1, next_attempt=$2, last_error=$3 WHERE id=$4`,
		attempts, next.UTC(), lastErr, id)
	return err
}

func (p *Postgres) MarkOutboxDeadLetter(ctx context.Context, id string, at time.Time, lastErr string) error {
	_, err := p.db.ExecContext(ctx, `UPDATE notify_outbox SET dead_lettered_at=$1, last_error=$2, attempts=attempts+1 WHERE id=$3`,
		at.UTC(), lastErr, id)
	return err
}

func scanOutboxPG(row interface{ Scan(dest ...any) error }) (domain.NotifyOutboxItem, error) {
	var item domain.NotifyOutboxItem
	var next, created time.Time
	var delivered sql.NullTime
	if err := row.Scan(&item.ID, &item.ChannelID, &item.IncidentID, &item.Payload, &item.Attempts, &next, &item.LastError, &delivered, &created); err != nil {
		return item, err
	}
	item.NextAttempt, item.CreatedAt = next.UTC(), created.UTC()
	if delivered.Valid {
		tm := delivered.Time.UTC()
		item.DeliveredAt = &tm
	}
	return item, nil
}

func (p *Postgres) UpsertStatusPage(ctx context.Context, sp domain.StatusPage) error {
	_, err := p.db.ExecContext(ctx, `INSERT INTO status_pages(id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT(id) DO UPDATE SET slug=EXCLUDED.slug, title=EXCLUDED.title, public=EXCLUDED.public,
branding=EXCLUDED.branding, incident_note=EXCLUDED.incident_note, monitor_ids=EXCLUDED.monitor_ids, updated_at=EXCLUDED.updated_at`,
		sp.ID, sp.Slug, sp.Title, sp.Public, sp.Branding, sp.IncidentNote, monitorIDsJSON(sp.MonitorIDs),
		sp.CreatedAt.UTC(), sp.UpdatedAt.UTC())
	return err
}

func (p *Postgres) GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error) {
	row := p.db.QueryRowContext(ctx, `SELECT id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at
FROM status_pages WHERE slug=$1`, slug)
	return scanStatusPagePG(row)
}

func (p *Postgres) ListStatusPages(ctx context.Context) ([]domain.StatusPage, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at
FROM status_pages ORDER BY slug COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.StatusPage
	for rows.Next() {
		sp, err := scanStatusPagePG(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

func (p *Postgres) DeleteStatusPage(ctx context.Context, id string) error {
	_, err := p.db.ExecContext(ctx, `DELETE FROM status_pages WHERE id=$1`, id)
	return err
}

func scanStatusPagePG(row interface{ Scan(dest ...any) error }) (domain.StatusPage, error) {
	var sp domain.StatusPage
	var mids string
	var created, updated time.Time
	if err := row.Scan(&sp.ID, &sp.Slug, &sp.Title, &sp.Public, &sp.Branding, &sp.IncidentNote, &mids, &created, &updated); err != nil {
		return sp, err
	}
	sp.MonitorIDs = parseMonitorIDs(mids)
	sp.CreatedAt, sp.UpdatedAt = created.UTC(), updated.UTC()
	return sp, nil
}

func (p *Postgres) ClearExpiredMaintenance(ctx context.Context, now time.Time) ([]domain.MonitorID, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id FROM monitors WHERE maintenance_until IS NOT NULL AND maintenance_until<$1`, now.UTC())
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
	_, err = p.db.ExecContext(ctx, `UPDATE monitors SET maintenance_until=NULL, updated_at=$1 WHERE maintenance_until IS NOT NULL AND maintenance_until<$2`,
		now.UTC(), now.UTC())
	return ids, err
}
