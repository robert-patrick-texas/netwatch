package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
)

// queryer is the part of *sql.DB and *sql.Tx the bucket helpers use.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// MergeRollup adds b to the stored bucket with the same monitor, kind and start.
// For a 1m bucket whose 15m window is already compacted, it adds b to that
// 15m bucket too, so a late write does not leave the 15m bucket short.
// Both writes are one transaction.
func (s *SQLite) MergeRollup(ctx context.Context, b domain.LatencyBucket) error {
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := mergeWithWindowSQLite(ctx, tx, b); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyObservationRollup stores obs and, only when obs is new, merges b as
// MergeRollup does. It is one transaction, so a replay of an observation that
// is already stored changes no bucket: rollups count each observation once.
// It reports whether obs was new.
func (s *SQLite) ApplyObservationRollup(ctx context.Context, obs domain.Observation, b domain.LatencyBucket) (bool, error) {
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := insertObservationSQLite(ctx, tx, obs)
	if err != nil || !inserted {
		return false, err
	}
	if err := mergeWithWindowSQLite(ctx, tx, b); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// mergeWithWindowSQLite merges b, and for a 1m bucket also its compacted 15m window.
func mergeWithWindowSQLite(ctx context.Context, q queryer, b domain.LatencyBucket) error {
	if err := mergeBucketSQLite(ctx, q, b, false); err != nil {
		return err
	}
	if b.Kind != domain.Bucket1m {
		return nil
	}
	delta := b
	delta.Kind = domain.Bucket15m
	delta.Start, delta.End = rollup.Align15m(b.Start)
	return mergeBucketSQLite(ctx, q, delta, true)
}

// mergeBucketSQLite merges b into the stored bucket. With onlyExisting, it
// writes nothing when no bucket is stored.
func mergeBucketSQLite(ctx context.Context, q queryer, b domain.LatencyBucket, onlyExisting bool) error {
	existing, err := getBucketSQLite(ctx, q, b.MonitorID, b.Kind, b.Start)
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
	return putBucketSQLite(ctx, q, b)
}

func putBucketSQLite(ctx context.Context, q queryer, b domain.LatencyBucket) error {
	hist, _ := json.Marshal(b.Hist)
	_, err := q.ExecContext(ctx, `INSERT INTO latency_buckets(
monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(monitor_id,kind,start_at) DO UPDATE SET
sent=excluded.sent, ok=excluded.ok, lost=excluded.lost, sum_rtt_ns=excluded.sum_rtt_ns,
min_rtt_ns=excluded.min_rtt_ns, max_rtt_ns=excluded.max_rtt_ns, hist=excluded.hist, sample_count=excluded.sample_count,
end_at=excluded.end_at`,
		string(b.MonitorID), string(b.Kind),
		b.Start.UTC().Format(sqlTimeFormat), b.End.UTC().Format(sqlTimeFormat),
		b.Sent, b.OK, b.Lost, b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs, string(hist), b.SampleCount)
	return err
}

func getBucketSQLite(ctx context.Context, q queryer, id domain.MonitorID, kind domain.BucketKind, start time.Time) (domain.LatencyBucket, error) {
	row := q.QueryRowContext(ctx, `SELECT monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count
FROM latency_buckets WHERE monitor_id=? AND kind=? AND start_at=?`,
		string(id), string(kind), start.UTC().Format(sqlTimeFormat))
	return scanBucket(row)
}

func scanBucket(row interface{ Scan(dest ...any) error }) (domain.LatencyBucket, error) {
	var b domain.LatencyBucket
	var mid, kind, start, end, hist string
	var sent, okc, lost, sum, min, max, samples int64
	if err := row.Scan(&mid, &kind, &start, &end, &sent, &okc, &lost, &sum, &min, &max, &hist, &samples); err != nil {
		return b, err
	}
	b.MonitorID = domain.MonitorID(mid)
	b.Kind = domain.BucketKind(kind)
	b.Start, _ = time.Parse(time.RFC3339Nano, start)
	b.End, _ = time.Parse(time.RFC3339Nano, end)
	b.Sent, b.OK, b.Lost = sent, okc, lost
	b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs = sum, min, max
	b.SampleCount = samples
	_ = json.Unmarshal([]byte(hist), &b.Hist)
	return b, nil
}

// ListBuckets returns buckets for a monitor in [from, to).
func (s *SQLite) ListBuckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]domain.LatencyBucket, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count
FROM latency_buckets WHERE monitor_id=? AND kind=? AND start_at>=? AND start_at<? ORDER BY start_at`,
		string(id), string(kind), from.UTC().Format(sqlTimeFormat), to.UTC().Format(sqlTimeFormat))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LatencyBucket
	for rows.Next() {
		b, err := scanBucket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// PurgeRetention deletes old raw observations and buckets past retention windows.
// Before it deletes 1m buckets, it builds any missing 15m bucket from them, so
// a downtime longer than the 1m retention loses no 15m history.
func (s *SQLite) PurgeRetention(ctx context.Context, now time.Time) error {
	rawCut := now.Add(-domain.RawRetention).UTC().Format(sqlTimeFormat)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM observations WHERE finished_at < ?`, rawCut); err != nil {
		return err
	}
	if err := s.compactBeforePurge(ctx, now.Add(-domain.Bucket1mRetain)); err != nil {
		return err
	}
	cut1 := now.Add(-domain.Bucket1mRetain).UTC().Format(sqlTimeFormat)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM latency_buckets WHERE kind=? AND start_at < ?`, string(domain.Bucket1m), cut1); err != nil {
		return err
	}
	cut15 := now.Add(-domain.Bucket15mRetain).UTC().Format(sqlTimeFormat)
	_, err := s.db.ExecContext(ctx, `DELETE FROM latency_buckets WHERE kind=? AND start_at < ?`, string(domain.Bucket15m), cut15)
	return err
}

// compactBeforePurge builds the missing 15m bucket of each window that has
// 1m buckets older than cut.
func (s *SQLite) compactBeforePurge(ctx context.Context, cut time.Time) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT monitor_id, start_at FROM latency_buckets WHERE kind=? AND start_at < ?`,
		string(domain.Bucket1m), cut.UTC().Format(sqlTimeFormat))
	if err != nil {
		return err
	}
	var wins []window
	seen := map[window]bool{}
	for rows.Next() {
		var mid, start string
		if err := rows.Scan(&mid, &start); err != nil {
			_ = rows.Close()
			return err
		}
		t, err := time.Parse(time.RFC3339Nano, start)
		if err != nil {
			continue
		}
		w := window{domain.MonitorID(mid), alignStart15(t)}
		if !seen[w] {
			seen[w] = true
			wins = append(wins, w)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, w := range wins {
		_, err := getBucketSQLite(ctx, s.db, w.id, domain.Bucket15m, w.start)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := s.Compact15m(ctx, w.id, w.start); err != nil {
			return err
		}
	}
	return nil
}

// window names one 15m bucket.
type window struct {
	id    domain.MonitorID
	start time.Time
}

func alignStart15(t time.Time) time.Time {
	s, _ := rollup.Align15m(t)
	return s
}

// PutRollup overwrites a latency bucket (used by Compact15m so re-runs are idempotent).
func (s *SQLite) PutRollup(ctx context.Context, b domain.LatencyBucket) error {
	return putBucketSQLite(ctx, s.db, b)
}

// Compact15m rebuilds the 15m bucket from 1m children (overwrite, not merge — idempotent).
func (s *SQLite) Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error {
	s.rollMu.Lock()
	defer s.rollMu.Unlock()
	start, end := rollup.Align15m(t)
	ones, err := s.ListBuckets(ctx, id, domain.Bucket1m, start, end)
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
	return s.PutRollup(ctx, merged)
}
