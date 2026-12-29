package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"netwatch/internal/domain"
)

// --- hosts and endpoints ---

func (s *sqlStore) UpsertHost(ctx context.Context, h domain.Host) error {
	_, err := s.c.exec(ctx, `INSERT INTO hosts(id,name,tags,created_at,updated_at) VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, tags=excluded.tags, updated_at=excluded.updated_at`,
		h.ID, h.Name, jsonText(h.Tags), h.CreatedAt, h.UpdatedAt)
	return err
}

func (s *sqlStore) ListHosts(ctx context.Context) ([]domain.Host, error) {
	return list(ctx, s.c, func(r scanner) (h domain.Host, err error) {
		err = r.Scan(&h.ID, &h.Name, jsonCol(&h.Tags), timeCol(&h.CreatedAt), timeCol(&h.UpdatedAt))
		return h, err
	}, `SELECT id,name,tags,created_at,updated_at FROM hosts ORDER BY id COLLATE "C"`)
}

const endpointCols = `id,host_id,name,target,ip_family,created_at,updated_at`

func scanEndpoint(r scanner) (e domain.Endpoint, err error) {
	err = r.Scan(&e.ID, &e.HostID, &e.Name, &e.Target, &e.IPFamily, timeCol(&e.CreatedAt), timeCol(&e.UpdatedAt))
	return e, err
}

func (s *sqlStore) UpsertEndpoint(ctx context.Context, e domain.Endpoint) error {
	_, err := s.c.exec(ctx, `INSERT INTO endpoints(`+endpointCols+`) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, target=excluded.target, ip_family=excluded.ip_family, updated_at=excluded.updated_at`,
		e.ID, e.HostID, e.Name, e.Target, e.IPFamily, e.CreatedAt, e.UpdatedAt)
	return err
}

func (s *sqlStore) ListEndpoints(ctx context.Context) ([]domain.Endpoint, error) {
	return list(ctx, s.c, scanEndpoint, `SELECT `+endpointCols+` FROM endpoints ORDER BY id COLLATE "C"`)
}

func (s *sqlStore) GetEndpoint(ctx context.Context, id domain.EndpointID) (domain.Endpoint, error) {
	return scanEndpoint(s.c.row(ctx, `SELECT `+endpointCols+` FROM endpoints WHERE id=?`, id))
}

// --- groups ---

func upsertGroup(ctx context.Context, c conn, g domain.Group) error {
	_, err := c.exec(ctx, `INSERT INTO groups(id,parent_id,name,interval_ns,tags) VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET parent_id=excluded.parent_id, name=excluded.name, interval_ns=excluded.interval_ns, tags=excluded.tags`,
		g.ID, g.ParentID, g.Name, g.IntervalNs, jsonText(g.Tags))
	return err
}

func (s *sqlStore) UpsertGroup(ctx context.Context, g domain.Group) error {
	return upsertGroup(ctx, s.c, g)
}

func listGroups(ctx context.Context, c conn) ([]domain.Group, error) {
	return list(ctx, c, func(r scanner) (g domain.Group, err error) {
		var parent domain.GroupID
		err = r.Scan(&g.ID, &parent, &g.Name, &g.IntervalNs, jsonCol(&g.Tags))
		if parent != "" {
			g.ParentID = &parent
		}
		return g, err
	}, `SELECT id,COALESCE(parent_id,''),name,COALESCE(interval_ns,0),tags FROM groups ORDER BY id COLLATE "C"`)
}

func (s *sqlStore) ListGroups(ctx context.Context) ([]domain.Group, error) {
	return listGroups(ctx, s.c)
}

// EnsureRootGroup returns the root group's ID, and creates the group when it is missing.
func (s *sqlStore) EnsureRootGroup(ctx context.Context) (domain.GroupID, error) {
	var id domain.GroupID
	err := s.tx(ctx, func(c conn) error {
		groups, err := listGroups(ctx, c)
		if err != nil {
			return err
		}
		for _, g := range groups {
			if g.Name == "root" && g.ParentID == nil {
				id = g.ID
				return nil
			}
		}
		id = domain.GroupID(domain.NewID())
		return upsertGroup(ctx, c, domain.Group{ID: id, Name: "root", IntervalNs: int64(domain.DefaultInterval)})
	})
	return id, err
}

// DeleteGroup removes a group that holds no group and no monitor. A monitor
// that only shows in the group counts too.
func (s *sqlStore) DeleteGroup(ctx context.Context, id domain.GroupID) error {
	return s.tx(ctx, func(c conn) error {
		groups, err := listGroups(ctx, c)
		if err != nil {
			return err
		}
		monitors, err := listMonitors(ctx, c)
		if err != nil {
			return err
		}
		inUse := slices.ContainsFunc(groups, func(g domain.Group) bool { return g.ParentID != nil && *g.ParentID == id }) ||
			slices.ContainsFunc(monitors, func(m domain.Monitor) bool {
				return m.PrimaryGroup == id || slices.Contains(m.DisplayGroups, id)
			})
		if inUse {
			return fmt.Errorf("group %s: %w", id, ErrGroupInUse)
		}
		if err := found(c.exec(ctx, `DELETE FROM groups WHERE id=?`, id)); err != nil {
			return fmt.Errorf("group %s: %w", id, err)
		}
		return nil
	})
}

// --- monitors ---

const monitorCols = `id,endpoint_id,primary_group_id,display_groups,name,type,params,interval_ns,timeout_ns,spread_n,
fail_threshold,recover_threshold,paused,maintenance_until,tags,created_at,updated_at`

func scanMonitor(r scanner) (m domain.Monitor, err error) {
	err = r.Scan(&m.ID, &m.EndpointID, &m.PrimaryGroup, jsonCol(&m.DisplayGroups), &m.Name, &m.Type, jsonCol(&m.Params),
		&m.IntervalNs, &m.TimeoutNs, &m.SpreadN, &m.FailThreshold, &m.RecoverThreshold, &m.Paused,
		nullTimeCol(&m.MaintenanceUntil), jsonCol(&m.Tags), timeCol(&m.CreatedAt), timeCol(&m.UpdatedAt))
	return m, err
}

// UpsertMonitor stores a monitor as given. SetPaused, SetMaintenance and
// UpdateMonitor change one that exists.
func (s *sqlStore) UpsertMonitor(ctx context.Context, m domain.Monitor) error {
	_, err := s.c.exec(ctx, `INSERT INTO monitors(`+monitorCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
endpoint_id=excluded.endpoint_id, primary_group_id=excluded.primary_group_id, display_groups=excluded.display_groups,
name=excluded.name, type=excluded.type, params=excluded.params, interval_ns=excluded.interval_ns,
timeout_ns=excluded.timeout_ns, spread_n=excluded.spread_n, fail_threshold=excluded.fail_threshold,
recover_threshold=excluded.recover_threshold, paused=excluded.paused, maintenance_until=excluded.maintenance_until,
tags=excluded.tags, updated_at=excluded.updated_at`,
		m.ID, m.EndpointID, m.PrimaryGroup, jsonText(m.DisplayGroups), m.Name, m.Type, jsonText(m.Params),
		m.IntervalNs, m.TimeoutNs, m.SpreadN, m.FailThreshold, m.RecoverThreshold, m.Paused,
		m.MaintenanceUntil, jsonText(m.Tags), m.CreatedAt, m.UpdatedAt)
	return err
}

func (s *sqlStore) GetMonitor(ctx context.Context, id domain.MonitorID) (domain.Monitor, error) {
	return scanMonitor(s.c.row(ctx, `SELECT `+monitorCols+` FROM monitors WHERE id=?`, id))
}

func listMonitors(ctx context.Context, c conn) ([]domain.Monitor, error) {
	return list(ctx, c, scanMonitor, `SELECT `+monitorCols+` FROM monitors ORDER BY id COLLATE "C"`)
}

func (s *sqlStore) ListMonitors(ctx context.Context) ([]domain.Monitor, error) {
	return listMonitors(ctx, s.c)
}

// UpdateMonitor writes a monitor's settings, and the target and IP family of
// its endpoint. The type, the pause and the maintenance stay as they are.
func (s *sqlStore) UpdateMonitor(ctx context.Context, m domain.Monitor, ep domain.Endpoint) error {
	now := s.Clock.Now()
	return s.tx(ctx, func(c conn) error {
		if err := found(c.exec(ctx, `UPDATE monitors SET primary_group_id=?, display_groups=?, name=?, params=?,
interval_ns=?, timeout_ns=?, spread_n=?, fail_threshold=?, recover_threshold=?, tags=?, updated_at=? WHERE id=?`,
			m.PrimaryGroup, jsonText(m.DisplayGroups), m.Name, jsonText(m.Params), m.IntervalNs, m.TimeoutNs, m.SpreadN,
			m.FailThreshold, m.RecoverThreshold, jsonText(m.Tags), now, m.ID)); err != nil {
			return fmt.Errorf("monitor %s: %w", m.ID, err)
		}
		if err := found(c.exec(ctx, `UPDATE endpoints SET target=?, ip_family=?, updated_at=?
WHERE id=(SELECT endpoint_id FROM monitors WHERE id=?)`, ep.Target, ep.IPFamily, now, m.ID)); err != nil {
			return fmt.Errorf("endpoint of monitor %s: %w", m.ID, err)
		}
		return nil
	})
}

// DeleteMonitor removes a monitor and all that belongs to it: its history, its
// incidents and their undelivered notifications, and its place in status pages.
// Its endpoint and host go too when nothing else uses them.
func (s *sqlStore) DeleteMonitor(ctx context.Context, id domain.MonitorID) error {
	now := s.Clock.Now()
	return s.tx(ctx, func(c conn) error {
		var endpoint domain.EndpointID
		var host domain.HostID
		err := c.row(ctx, `SELECT endpoint_id, COALESCE((SELECT host_id FROM endpoints WHERE id=endpoint_id),'')
FROM monitors WHERE id=?`, id).Scan(&endpoint, &host)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("monitor %s: %w", id, ErrNotFound)
		}
		if err != nil {
			return err
		}
		for _, d := range []struct {
			q   string
			arg any
		}{
			{`DELETE FROM notify_outbox WHERE delivered_at IS NULL AND incident_id IN (SELECT id FROM incidents WHERE monitor_id=?)`, id},
			{`DELETE FROM incidents WHERE monitor_id=?`, id},
			{`DELETE FROM alert_state WHERE monitor_id=?`, id},
			{`DELETE FROM observations WHERE monitor_id=?`, id},
			{`DELETE FROM latency_buckets WHERE monitor_id=?`, id},
			{`DELETE FROM monitor_exclusions WHERE monitor_id=?`, id},
			{`DELETE FROM monitors WHERE id=?`, id},
			{`DELETE FROM endpoints WHERE id=? AND id NOT IN (SELECT endpoint_id FROM monitors)`, endpoint},
			{`DELETE FROM hosts WHERE id=? AND id NOT IN (SELECT host_id FROM endpoints)`, host},
		} {
			if _, err := c.exec(ctx, d.q, d.arg); err != nil {
				return err
			}
		}
		pages, err := listStatusPages(ctx, c)
		if err != nil {
			return err
		}
		for _, sp := range pages {
			if !slices.Contains(sp.MonitorIDs, id) {
				continue
			}
			left := slices.DeleteFunc(sp.MonitorIDs, func(m domain.MonitorID) bool { return m == id })
			if _, err := c.exec(ctx, `UPDATE status_pages SET monitor_ids=?, updated_at=? WHERE id=?`, jsonText(left), now, sp.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearExpiredMaintenance clears maintenance_until when it is before now, and
// returns the monitors it changed.
func (s *sqlStore) ClearExpiredMaintenance(ctx context.Context, now time.Time) ([]domain.MonitorID, error) {
	return list(ctx, s.c, func(r scanner) (id domain.MonitorID, err error) {
		err = r.Scan(&id)
		return id, err
	}, `UPDATE monitors SET maintenance_until=NULL, updated_at=? WHERE maintenance_until<? RETURNING id`, now, now)
}
