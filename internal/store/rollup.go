package store

import (
	"context"
	"encoding/json"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
)

// MergeRollup upserts/merges a latency bucket (SQLite).
func (s *SQLite) MergeRollup(ctx context.Context, b domain.LatencyBucket) error {
	existing, err := s.getBucket(ctx, b.MonitorID, b.Kind, b.Start)
	if err == nil {
		b = rollup.MergeBuckets(existing, b)
	}
	hist, _ := json.Marshal(b.Hist)
	_, err = s.db.ExecContext(ctx, `INSERT INTO latency_buckets(
monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(monitor_id,kind,start_at) DO UPDATE SET
sent=excluded.sent, ok=excluded.ok, lost=excluded.lost, sum_rtt_ns=excluded.sum_rtt_ns,
min_rtt_ns=excluded.min_rtt_ns, max_rtt_ns=excluded.max_rtt_ns, hist=excluded.hist, sample_count=excluded.sample_count,
end_at=excluded.end_at`,
		string(b.MonitorID), string(b.Kind),
		b.Start.UTC().Format(time.RFC3339Nano), b.End.UTC().Format(time.RFC3339Nano),
		b.Sent, b.OK, b.Lost, b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs, string(hist), b.SampleCount)
	return err
}

func (s *SQLite) getBucket(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, start time.Time) (domain.LatencyBucket, error) {
	row := s.db.QueryRowContext(ctx, `SELECT monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count
FROM latency_buckets WHERE monitor_id=? AND kind=? AND start_at=?`,
		string(id), string(kind), start.UTC().Format(time.RFC3339Nano))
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
		string(id), string(kind), from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano))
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
func (s *SQLite) PurgeRetention(ctx context.Context, now time.Time) error {
	rawCut := now.Add(-domain.RawRetention).UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM observations WHERE finished_at < ?`, rawCut); err != nil {
		return err
	}
	cut1 := now.Add(-domain.Bucket1mRetain).UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM latency_buckets WHERE kind=? AND start_at < ?`, string(domain.Bucket1m), cut1); err != nil {
		return err
	}
	cut15 := now.Add(-domain.Bucket15mRetain).UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `DELETE FROM latency_buckets WHERE kind=? AND start_at < ?`, string(domain.Bucket15m), cut15)
	return err
}

// PutRollup overwrites a latency bucket (used by Compact15m so re-runs are idempotent).
func (s *SQLite) PutRollup(ctx context.Context, b domain.LatencyBucket) error {
	hist, _ := json.Marshal(b.Hist)
	_, err := s.db.ExecContext(ctx, `INSERT INTO latency_buckets(
monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(monitor_id,kind,start_at) DO UPDATE SET
sent=excluded.sent, ok=excluded.ok, lost=excluded.lost, sum_rtt_ns=excluded.sum_rtt_ns,
min_rtt_ns=excluded.min_rtt_ns, max_rtt_ns=excluded.max_rtt_ns, hist=excluded.hist, sample_count=excluded.sample_count,
end_at=excluded.end_at`,
		string(b.MonitorID), string(b.Kind),
		b.Start.UTC().Format(time.RFC3339Nano), b.End.UTC().Format(time.RFC3339Nano),
		b.Sent, b.OK, b.Lost, b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs, string(hist), b.SampleCount)
	return err
}

// Compact15m rebuilds the 15m bucket from 1m children (overwrite, not merge — idempotent).
func (s *SQLite) Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error {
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
