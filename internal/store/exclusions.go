package store

import (
	"context"
	"fmt"
	"time"

	"netwatch/internal/domain"
)

// SetPaused pauses or resumes a monitor, and keeps the pause in its history.
func (s *sqlStore) SetPaused(ctx context.Context, id domain.MonitorID, paused bool) error {
	now := s.Clock.Now()
	end := &now
	if paused {
		end = nil
	}
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		if err := found(c.exec(ctx, `UPDATE monitors SET paused=?, updated_at=? WHERE id=?`, paused, now, id)); err != nil {
			return fmt.Errorf("monitor %s: %w", id, err)
		}
		return setExclusion(ctx, c, id, domain.ExclusionPause, now, end)
	})
}

// SetMaintenance sets the end of a monitor's maintenance, or clears it with a
// nil until, and keeps the window in the monitor's history.
func (s *sqlStore) SetMaintenance(ctx context.Context, id domain.MonitorID, until *time.Time) error {
	now := s.Clock.Now()
	end := &now
	if until != nil && until.After(now) {
		end = until
	}
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		if err := found(c.exec(ctx, `UPDATE monitors SET maintenance_until=?, updated_at=? WHERE id=?`, until, now, id)); err != nil {
			return fmt.Errorf("monitor %s: %w", id, err)
		}
		return setExclusion(ctx, c, id, domain.ExclusionMaintenance, now, end)
	})
}

// setExclusion moves the end of the monitor's active exclusion of this kind.
// With none active, it starts one at now, unless end is now too. An exclusion
// that ended before now stays as it was.
func setExclusion(ctx context.Context, c conn, id domain.MonitorID, kind domain.ExclusionKind, now time.Time, end *time.Time) error {
	n, err := c.exec(ctx, `UPDATE monitor_exclusions SET end_at=?
WHERE monitor_id=? AND kind=? AND (end_at IS NULL OR end_at>?)`, end, id, kind, now)
	if err != nil || n > 0 || (end != nil && !end.After(now)) {
		return err
	}
	_, err = c.exec(ctx, `INSERT INTO monitor_exclusions(monitor_id,kind,start_at,end_at) VALUES(?,?,?,?)
ON CONFLICT(monitor_id,kind,start_at) DO UPDATE SET end_at=excluded.end_at`, id, kind, now, end)
	return err
}

// ListExclusions returns the exclusions that overlap [from, to), oldest first.
// One that ended when it started covers no time, and is left out.
func (s *sqlStore) ListExclusions(ctx context.Context, id domain.MonitorID, from, to time.Time) ([]domain.Exclusion, error) {
	return list(ctx, s.c, func(r scanner) (e domain.Exclusion, err error) {
		err = r.Scan(&e.MonitorID, &e.Kind, timeCol(&e.Start), nullTimeCol(&e.End))
		return e, err
	}, `SELECT monitor_id,kind,start_at,end_at FROM monitor_exclusions
WHERE monitor_id=? AND start_at<? AND (end_at IS NULL OR (end_at>? AND end_at>start_at))
ORDER BY start_at, kind COLLATE "C"`, id, to, from)
}

// matchExclusions brings the history in line with monitors that 0.1.0 changed,
// before the upgrade or after a rollback to it: 0.1.0 keeps no history. The
// monitor's updated_at is the best time it has for the change.
func matchExclusions(ctx context.Context, c conn) error {
	for _, q := range []string{
		// End what goes on after the change, but is not what the monitor has.
		`UPDATE monitor_exclusions SET end_at=(SELECT updated_at FROM monitors WHERE id=monitor_id)
WHERE EXISTS (SELECT 1 FROM monitors WHERE id=monitor_id AND (
  (kind='pause' AND end_at IS NULL AND NOT paused) OR
  (kind='maintenance' AND end_at>updated_at AND (maintenance_until IS NULL OR maintenance_until<>end_at))))`,
		`INSERT INTO monitor_exclusions(monitor_id,kind,start_at)
SELECT id,'pause',updated_at FROM monitors WHERE paused AND NOT EXISTS (
  SELECT 1 FROM monitor_exclusions WHERE monitor_id=monitors.id AND kind='pause' AND end_at IS NULL)`,
		`INSERT INTO monitor_exclusions(monitor_id,kind,start_at,end_at)
SELECT id,'maintenance',updated_at,maintenance_until FROM monitors WHERE maintenance_until>updated_at AND NOT EXISTS (
  SELECT 1 FROM monitor_exclusions WHERE monitor_id=monitors.id AND kind='maintenance' AND end_at=maintenance_until)`,
	} {
		if _, err := c.exec(ctx, q); err != nil {
			return fmt.Errorf("exclusions: %w", err)
		}
	}
	return nil
}
