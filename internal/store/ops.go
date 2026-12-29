package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"netwatch/internal/domain"
)

// --- tokens ---

const tokenCols = `id,name,role,hash,created_at,revoked_at,last_used_at`

func scanToken(r scanner) (t domain.APIToken, err error) {
	err = r.Scan(&t.ID, &t.Name, &t.Role, &t.Hash, timeCol(&t.CreatedAt), nullTimeCol(&t.RevokedAt), nullTimeCol(&t.LastUsed))
	return t, err
}

func (s *sqlStore) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	return list(ctx, s.c, scanToken, `SELECT `+tokenCols+` FROM api_tokens ORDER BY created_at, id COLLATE "C"`)
}

func (s *sqlStore) PutToken(ctx context.Context, t domain.APIToken) error {
	_, err := s.c.exec(ctx, `INSERT INTO api_tokens(`+tokenCols+`) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, role=excluded.role, hash=excluded.hash,
revoked_at=excluded.revoked_at, last_used_at=excluded.last_used_at`,
		t.ID, t.Name, t.Role, t.Hash, t.CreatedAt, t.RevokedAt, t.LastUsed)
	return err
}

func (s *sqlStore) GetTokenByHash(ctx context.Context, hash string) (domain.APIToken, error) {
	return scanToken(s.c.row(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE hash=?`, hash))
}

func (s *sqlStore) RevokeToken(ctx context.Context, id string) error {
	if err := found(s.c.exec(ctx, `UPDATE api_tokens SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, s.Clock.Now(), id)); err != nil {
		return fmt.Errorf("token %s: %w", id, err)
	}
	return nil
}

func (s *sqlStore) TouchToken(ctx context.Context, id string, at time.Time) error {
	_, err := s.c.exec(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, at, id)
	return err
}

// --- incidents ---

const incidentCols = `id,monitor_id,opened_at,resolved_at,state,message,dedup_key`

func scanIncident(r scanner) (inc domain.Incident, err error) {
	err = r.Scan(&inc.ID, &inc.MonitorID, timeCol(&inc.OpenedAt), nullTimeCol(&inc.ResolvedAt), &inc.State, &inc.Message, &inc.DedupKey)
	return inc, err
}

// OpenIncident stores a new incident. It returns ErrNoMonitor when the monitor
// was deleted: nothing would ever resolve the incident.
func (s *sqlStore) OpenIncident(ctx context.Context, inc domain.Incident) error {
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		_, err := c.insertFor(ctx, inc.MonitorID, `INSERT INTO incidents(`+incidentCols+`) SELECT ?,?,?,?,?,?,?`, ``,
			inc.ID, inc.MonitorID, inc.OpenedAt, inc.ResolvedAt, inc.State, inc.Message, inc.DedupKey)
		return err
	})
}

func (s *sqlStore) ResolveIncident(ctx context.Context, id string, at time.Time) error {
	_, err := s.c.exec(ctx, `UPDATE incidents SET resolved_at=? WHERE id=? AND resolved_at IS NULL`, at, id)
	return err
}

// SetIncidentState changes the state of an incident, with the reason.
func (s *sqlStore) SetIncidentState(ctx context.Context, id string, state domain.CheckState, message string) error {
	_, err := s.c.exec(ctx, `UPDATE incidents SET state=?, message=? WHERE id=?`, state, message, id)
	return err
}

func (s *sqlStore) ListIncidents(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Incident, error) {
	return list(ctx, s.c, scanIncident, `SELECT `+incidentCols+` FROM incidents
WHERE monitor_id=? ORDER BY opened_at DESC, id COLLATE "C" DESC LIMIT ?`, id, orDefault(limit))
}

func (s *sqlStore) FindOpenIncident(ctx context.Context, id domain.MonitorID) (domain.Incident, error) {
	return scanIncident(s.c.row(ctx, `SELECT `+incidentCols+` FROM incidents
WHERE monitor_id=? AND resolved_at IS NULL ORDER BY opened_at DESC, id COLLATE "C" DESC LIMIT 1`, id))
}

// --- notify channels and outbox ---

const channelCols = `id,name,type,params,enabled,created_at`

func scanChannel(r scanner) (ch domain.NotifyChannel, err error) {
	err = r.Scan(&ch.ID, &ch.Name, &ch.Type, jsonCol(&ch.Params), &ch.Enabled, timeCol(&ch.CreatedAt))
	return ch, err
}

func (s *sqlStore) UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) error {
	_, err := s.c.exec(ctx, `INSERT INTO notify_channels(`+channelCols+`) VALUES(?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, type=excluded.type, params=excluded.params, enabled=excluded.enabled`,
		ch.ID, ch.Name, ch.Type, jsonText(ch.Params), ch.Enabled, ch.CreatedAt)
	return err
}

func (s *sqlStore) ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error) {
	return list(ctx, s.c, scanChannel, `SELECT `+channelCols+` FROM notify_channels ORDER BY name COLLATE "C", id COLLATE "C"`)
}

func (s *sqlStore) GetNotifyChannel(ctx context.Context, id string) (domain.NotifyChannel, error) {
	return scanChannel(s.c.row(ctx, `SELECT `+channelCols+` FROM notify_channels WHERE id=?`, id))
}

const outboxCols = `id,channel_id,incident_id,payload,attempts,next_attempt,last_error,delivered_at,created_at`

func (s *sqlStore) EnqueueOutbox(ctx context.Context, it domain.NotifyOutboxItem) error {
	_, err := s.c.exec(ctx, `INSERT INTO notify_outbox(`+outboxCols+`) VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO NOTHING`,
		it.ID, it.ChannelID, it.IncidentID, it.Payload, it.Attempts, it.NextAttempt, it.LastError, it.DeliveredAt, it.CreatedAt)
	return err
}

func (s *sqlStore) LastNotice(ctx context.Context, incidentID string) (payload string, err error) {
	err = s.c.row(ctx, `SELECT payload FROM notify_outbox WHERE incident_id=? ORDER BY created_at DESC, id COLLATE "C" LIMIT 1`, incidentID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return payload, err
}

func (s *sqlStore) ListDueOutbox(ctx context.Context, now time.Time, limit int) ([]domain.NotifyOutboxItem, error) {
	return list(ctx, s.c, func(r scanner) (it domain.NotifyOutboxItem, err error) {
		err = r.Scan(&it.ID, &it.ChannelID, &it.IncidentID, &it.Payload, &it.Attempts, timeCol(&it.NextAttempt),
			&it.LastError, nullTimeCol(&it.DeliveredAt), timeCol(&it.CreatedAt))
		return it, err
	}, `SELECT `+outboxCols+` FROM (
  SELECT `+outboxCols+`, row_number() OVER (PARTITION BY channel_id ORDER BY next_attempt, id COLLATE "C") AS place
  FROM notify_outbox n WHERE delivered_at IS NULL AND dead_lettered_at IS NULL AND next_attempt<=? AND NOT EXISTS (
    SELECT 1 FROM notify_outbox WHERE incident_id<>'' AND incident_id=n.incident_id AND channel_id=n.channel_id AND created_at<n.created_at
    AND delivered_at IS NULL AND dead_lettered_at IS NULL)) due
WHERE place<=? ORDER BY next_attempt, id COLLATE "C"`,
		now, orDefault(limit))
}

func (s *sqlStore) MarkOutboxDelivered(ctx context.Context, id string, at time.Time) error {
	_, err := s.c.exec(ctx, `UPDATE notify_outbox SET delivered_at=? WHERE id=?`, at, id)
	return err
}

func (s *sqlStore) MarkOutboxRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string) error {
	_, err := s.c.exec(ctx, `UPDATE notify_outbox SET attempts=?, next_attempt=?, last_error=? WHERE id=?`, attempts, next, lastErr, id)
	return err
}

func (s *sqlStore) MarkOutboxDeadLetter(ctx context.Context, id string, at time.Time, lastErr string) error {
	_, err := s.c.exec(ctx, `UPDATE notify_outbox SET dead_lettered_at=?, last_error=?, attempts=attempts+1 WHERE id=?`, at, lastErr, id)
	return err
}

// --- status pages ---

const pageCols = `id,slug,title,public,branding,incident_note,monitor_ids,created_at,updated_at`

func scanPage(r scanner) (sp domain.StatusPage, err error) {
	err = r.Scan(&sp.ID, &sp.Slug, &sp.Title, &sp.Public, &sp.Branding, &sp.IncidentNote, jsonCol(&sp.MonitorIDs),
		timeCol(&sp.CreatedAt), timeCol(&sp.UpdatedAt))
	return sp, err
}

// UpsertStatusPage stores a page as given. It is a transaction, so that it waits
// for a DeleteMonitor that runs now: that one writes back the monitor list it read.
func (s *sqlStore) UpsertStatusPage(ctx context.Context, sp domain.StatusPage) error {
	if sp.MonitorIDs == nil {
		sp.MonitorIDs = []domain.MonitorID{} // the API shows [], not null
	}
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		_, err := c.exec(ctx, `INSERT INTO status_pages(`+pageCols+`) VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET slug=excluded.slug, title=excluded.title, public=excluded.public,
branding=excluded.branding, incident_note=excluded.incident_note, monitor_ids=excluded.monitor_ids, updated_at=excluded.updated_at`,
			sp.ID, sp.Slug, sp.Title, sp.Public, sp.Branding, sp.IncidentNote, jsonText(sp.MonitorIDs), sp.CreatedAt, sp.UpdatedAt)
		return err
	})
}

func (s *sqlStore) GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error) {
	return scanPage(s.c.row(ctx, `SELECT `+pageCols+` FROM status_pages WHERE slug=?`, slug))
}

func listStatusPages(ctx context.Context, c conn) ([]domain.StatusPage, error) {
	return list(ctx, c, scanPage, `SELECT `+pageCols+` FROM status_pages ORDER BY slug COLLATE "C"`)
}

func (s *sqlStore) ListStatusPages(ctx context.Context) ([]domain.StatusPage, error) {
	return listStatusPages(ctx, s.c)
}

func (s *sqlStore) DeleteStatusPage(ctx context.Context, id string) error {
	_, err := s.c.exec(ctx, `DELETE FROM status_pages WHERE id=?`, id)
	return err
}
