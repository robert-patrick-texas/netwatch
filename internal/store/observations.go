package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
)

// obsCols leaves out jitter_ns, which is NULL in the rows of old versions.
const obsCols = `id,monitor_id,scheduled_at,started_at,finished_at,elapsed_ns,outcome,message,
sent,ok,timeouts,never_attempted,rtts_ns,http_status,resolved_ip,collector_self`

const selectObs = `SELECT ` + obsCols + `,COALESCE(jitter_ns,0) FROM observations `

func scanObservation(r scanner) (o domain.Observation, err error) {
	err = r.Scan(&o.ID, &o.MonitorID, timeCol(&o.ScheduledAt), timeCol(&o.StartedAt), timeCol(&o.FinishedAt),
		&o.ElapsedNs, &o.Outcome, &o.Message, &o.Sent, &o.OK, &o.Timeouts, &o.NeverAttempted, jsonCol(&o.RTTsNs),
		&o.HTTPStatus, &o.ResolvedIP, &o.CollectorSelf, &o.JitterNs)
	return o, err
}

// insertFor runs an INSERT ... SELECT for a monitor, only when the monitor
// exists, and reports whether it wrote a row. It returns ErrNoMonitor when the
// monitor was deleted. It runs in a transaction, so no delete comes in between.
func (c conn) insertFor(ctx context.Context, id domain.MonitorID, insert, onConflict string, args ...any) (bool, error) {
	n, err := c.exec(ctx, insert+` WHERE EXISTS (SELECT 1 FROM monitors WHERE id=?) `+onConflict, append(args, id)...)
	if err != nil || n > 0 {
		return n > 0, err
	}
	// No row: it was there already, or the monitor is gone.
	err = c.row(ctx, `SELECT 1 FROM monitors WHERE id=?`, id).Scan(new(int))
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("monitor %s: %w", id, ErrNoMonitor)
	}
	return false, err
}

// insertObservation stores obs and reports whether it was new.
func insertObservation(ctx context.Context, c conn, obs domain.Observation) (bool, error) {
	return c.insertFor(ctx, obs.MonitorID, `INSERT INTO observations(`+obsCols+`,jitter_ns)
SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?`, `ON CONFLICT(id) DO NOTHING`,
		obs.ID, obs.MonitorID, obs.ScheduledAt, obs.StartedAt, obs.FinishedAt,
		obs.ElapsedNs, obs.Outcome, obs.Message, obs.Sent, obs.OK, obs.Timeouts, obs.NeverAttempted, jsonText(obs.RTTsNs),
		obs.HTTPStatus, obs.ResolvedIP, obs.CollectorSelf, obs.JitterNs)
}

// ApplyObservation stores obs and, only when obs is new, adds it to its 1m
// bucket. It is one transaction, so an observation that is already stored
// changes nothing: the buckets count each one once. A check that netwatch itself
// could not run says nothing about the target, so it changes no bucket. It
// reports whether obs was new.
func (s *sqlStore) ApplyObservation(ctx context.Context, obs domain.Observation) (bool, error) {
	var isNew bool
	err := s.tx(ctx, func(ctx context.Context, c conn) (err error) {
		if isNew, err = insertObservation(ctx, c, obs); err != nil || !isNew || obs.CollectorSelf {
			return err
		}
		start, end := rollup.Align1m(obs.FinishedAt)
		return mergeWithWindow(ctx, c, rollup.FromObservation(obs.MonitorID, start, end, obs))
	})
	return isNew && err == nil, err
}

// ListObservations returns a monitor's last observations, newest first.
func (s *sqlStore) ListObservations(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Observation, error) {
	return list(ctx, s.c, scanObservation, selectObs+
		`WHERE monitor_id=? ORDER BY finished_at DESC, id COLLATE "C" DESC LIMIT ?`, id, orDefault(limit))
}

// ListObservationsBetween returns the observations that finished in [from, to), oldest first.
func (s *sqlStore) ListObservationsBetween(ctx context.Context, id domain.MonitorID, from, to time.Time) ([]domain.Observation, error) {
	return list(ctx, s.c, scanObservation, selectObs+
		`WHERE monitor_id=? AND finished_at>=? AND finished_at<? ORDER BY finished_at, id COLLATE "C"`, id, from, to)
}

// ListObservationsBefore returns the last observations that finished before t, newest first.
func (s *sqlStore) ListObservationsBefore(ctx context.Context, id domain.MonitorID, t time.Time, limit int) ([]domain.Observation, error) {
	return list(ctx, s.c, scanObservation, selectObs+
		`WHERE monitor_id=? AND finished_at<? ORDER BY finished_at DESC, id COLLATE "C" DESC LIMIT ?`, id, t, orDefault(limit))
}

// ListLatest returns the last result of each monitor that has one, with the
// outcomes of its last n results. It is one statement for all monitors, because
// every open browser asks for this list every 2 seconds.
func (s *sqlStore) ListLatest(ctx context.Context, n int) ([]domain.Latest, error) {
	const last = ` FROM observations WHERE monitor_id=m.id ORDER BY finished_at DESC, id COLLATE "C" DESC LIMIT `
	return list(ctx, s.c, func(r scanner) (l domain.Latest, err error) {
		var recent string
		err = r.Scan(&l.MonitorID, timeCol(&l.FinishedAt), &l.Outcome, &l.Message, jsonCol(&l.RTTsNs), &l.JitterNs, &l.CollectorSelf, &recent)
		for o := range strings.SplitSeq(recent, ",") {
			l.Recent = append(l.Recent, domain.Outcome(o))
		}
		return l, err
	}, `SELECT m.id, o.finished_at, o.outcome, o.message, o.rtts_ns, COALESCE(o.jitter_ns,0), o.collector_self,
(SELECT string_agg(CASE WHEN collector_self THEN '`+string(domain.OutcomeNotRun)+`' ELSE outcome END, ',' ORDER BY finished_at, id COLLATE "C")
FROM (SELECT outcome, collector_self, finished_at, id`+last+`?) r)
FROM monitors m JOIN observations o ON o.id=(SELECT id`+last+`1) ORDER BY m.id COLLATE "C"`, n)
}

const selectAlertState = `SELECT monitor_id,state,consecutive_fail,consecutive_ok,last_outcome,last_at,updated_at FROM alert_state `

func scanAlertState(r scanner) (st domain.AlertState, err error) {
	err = r.Scan(&st.MonitorID, &st.State, &st.ConsecutiveFail, &st.ConsecutiveOK, &st.LastOutcome, timeCol(&st.LastAt), timeCol(&st.UpdatedAt))
	return st, err
}

// GetAlertState returns the stored state, or StateUnknown when there is none.
func (s *sqlStore) GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error) {
	st, err := scanAlertState(s.c.row(ctx, selectAlertState+`WHERE monitor_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AlertState{MonitorID: id, State: domain.StateUnknown}, nil
	}
	return st, err
}

// ListAlertStates returns the stored states. A monitor with no result has none.
func (s *sqlStore) ListAlertStates(ctx context.Context) ([]domain.AlertState, error) {
	return list(ctx, s.c, scanAlertState, selectAlertState+`ORDER BY monitor_id COLLATE "C"`)
}

// PutAlertState stores a monitor's state. It returns ErrNoMonitor when the
// monitor was deleted.
func (s *sqlStore) PutAlertState(ctx context.Context, st domain.AlertState) error {
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		_, err := c.insertFor(ctx, st.MonitorID, `INSERT INTO alert_state(monitor_id,state,consecutive_fail,consecutive_ok,last_outcome,last_at,updated_at)
SELECT ?,?,?,?,?,?,?`, `ON CONFLICT(monitor_id) DO UPDATE SET state=excluded.state, consecutive_fail=excluded.consecutive_fail,
consecutive_ok=excluded.consecutive_ok, last_outcome=excluded.last_outcome, last_at=excluded.last_at, updated_at=excluded.updated_at`,
			st.MonitorID, st.State, st.ConsecutiveFail, st.ConsecutiveOK, st.LastOutcome, st.LastAt, st.UpdatedAt)
		return err
	})
}
