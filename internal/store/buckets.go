package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
)

const bucketCols = `monitor_id,kind,start_at,end_at,sent,ok,lost,sum_rtt_ns,min_rtt_ns,max_rtt_ns,hist,sample_count`

func scanBucket(r scanner) (b domain.LatencyBucket, err error) {
	err = r.Scan(&b.MonitorID, &b.Kind, timeCol(&b.Start), timeCol(&b.End), &b.Sent, &b.OK, &b.Lost,
		&b.SumRTTNs, &b.MinRTTNs, &b.MaxRTTNs, jsonCol(&b.Hist), &b.SampleCount)
	return b, err
}

func getBucket(ctx context.Context, c conn, id domain.MonitorID, kind domain.BucketKind, start time.Time) (domain.LatencyBucket, error) {
	return scanBucket(c.row(ctx, `SELECT `+bucketCols+` FROM latency_buckets WHERE monitor_id=? AND kind=? AND start_at=?`,
		id, kind, start))
}

// putBucket stores b in place of the bucket with the same monitor, kind and start.
func putBucket(ctx context.Context, c conn, b domain.LatencyBucket) error {
	_, err := c.exec(ctx, `INSERT INTO latency_buckets(`+bucketCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(monitor_id,kind,start_at) DO UPDATE SET
sent=excluded.sent, ok=excluded.ok, lost=excluded.lost, sum_rtt_ns=excluded.sum_rtt_ns,
min_rtt_ns=excluded.min_rtt_ns, max_rtt_ns=excluded.max_rtt_ns, hist=excluded.hist, sample_count=excluded.sample_count,
end_at=excluded.end_at`,
		b.MonitorID, b.Kind, b.Start, b.End, b.Sent, b.OK, b.Lost, b.SumRTTNs, b.MinRTTNs, b.MaxRTTNs, jsonText(b.Hist), b.SampleCount)
	return err
}

// MergeRollup adds b to the stored bucket with the same monitor, kind and start.
// For a 1m bucket whose 15m window is already compacted, it adds b to that
// 15m bucket too, so a late write does not leave the 15m bucket short.
// Both writes are one transaction.
func (s *sqlStore) MergeRollup(ctx context.Context, b domain.LatencyBucket) error {
	return s.tx(ctx, func(c conn) error { return mergeWithWindow(ctx, c, b) })
}

// mergeWithWindow merges b, and for a 1m bucket also its compacted 15m window.
func mergeWithWindow(ctx context.Context, c conn, b domain.LatencyBucket) error {
	if err := mergeBucket(ctx, c, b, false); err != nil {
		return err
	}
	if b.Kind != domain.Bucket1m {
		return nil
	}
	b.Kind = domain.Bucket15m
	b.Start, b.End = rollup.Align15m(b.Start)
	return mergeBucket(ctx, c, b, true)
}

// mergeBucket merges b into the stored bucket. With onlyExisting, it writes
// nothing when no bucket is stored.
func mergeBucket(ctx context.Context, c conn, b domain.LatencyBucket, onlyExisting bool) error {
	existing, err := getBucket(ctx, c, b.MonitorID, b.Kind, b.Start)
	switch {
	case err == nil:
		b = rollup.MergeBuckets(existing, b)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	case onlyExisting:
		return nil
	}
	return putBucket(ctx, c, b)
}

func listBuckets(ctx context.Context, c conn, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]domain.LatencyBucket, error) {
	return list(ctx, c, scanBucket, `SELECT `+bucketCols+` FROM latency_buckets
WHERE monitor_id=? AND kind=? AND start_at>=? AND start_at<? ORDER BY start_at`, id, kind, from, to)
}

// ListBuckets returns buckets for a monitor in [from, to).
func (s *sqlStore) ListBuckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]domain.LatencyBucket, error) {
	return listBuckets(ctx, s.c, id, kind, from, to)
}

// Compact15m rebuilds the 15m bucket that holds t from its 1m buckets. It
// overwrites the stored one, so a second run changes nothing.
func (s *sqlStore) Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error {
	return s.tx(ctx, func(c conn) error {
		start, end := rollup.Align15m(t)
		ones, err := listBuckets(ctx, c, id, domain.Bucket1m, start, end)
		if err != nil {
			return err
		}
		merged := domain.LatencyBucket{MonitorID: id, Kind: domain.Bucket15m, Start: start, End: end}
		for _, b := range ones {
			merged = rollup.MergeBuckets(merged, b)
		}
		if merged.SampleCount == 0 && merged.Sent == 0 {
			return nil
		}
		return putBucket(ctx, c, merged)
	})
}

// PurgeRetention deletes old raw observations and buckets past retention windows,
// and the exclusions that ended before the longest history.
// Before it deletes 1m buckets, it builds any missing 15m bucket from them, so
// a downtime longer than the 1m retention loses no 15m history.
func (s *sqlStore) PurgeRetention(ctx context.Context, now time.Time) error {
	if _, err := s.c.exec(ctx, `DELETE FROM observations WHERE finished_at < ?`, now.Add(-domain.RawRetention)); err != nil {
		return err
	}
	cut1m := now.Add(-domain.Bucket1mRetain)
	if err := s.compactBeforePurge(ctx, cut1m); err != nil {
		return err
	}
	const purgeBuckets = `DELETE FROM latency_buckets WHERE kind=? AND start_at < ?`
	if _, err := s.c.exec(ctx, purgeBuckets, domain.Bucket1m, cut1m); err != nil {
		return err
	}
	cut15m := now.Add(-domain.Bucket15mRetain)
	if _, err := s.c.exec(ctx, purgeBuckets, domain.Bucket15m, cut15m); err != nil {
		return err
	}
	_, err := s.c.exec(ctx, `DELETE FROM monitor_exclusions WHERE end_at < ?`, cut15m)
	return err
}

// compactBeforePurge builds the missing 15m bucket of each window that has
// 1m buckets older than cut.
func (s *sqlStore) compactBeforePurge(ctx context.Context, cut time.Time) error {
	type window struct {
		id    domain.MonitorID
		start time.Time
	}
	wins, err := list(ctx, s.c, func(r scanner) (w window, err error) {
		err = r.Scan(&w.id, timeCol(&w.start))
		w.start, _ = rollup.Align15m(w.start)
		return w, err
	}, `SELECT DISTINCT monitor_id, start_at FROM latency_buckets WHERE kind=? AND start_at < ?`, domain.Bucket1m, cut)
	if err != nil {
		return err
	}
	seen := map[window]bool{}
	for _, w := range wins {
		if seen[w] {
			continue
		}
		seen[w] = true
		_, err := getBucket(ctx, s.c, w.id, domain.Bucket15m, w.start)
		if errors.Is(err, sql.ErrNoRows) {
			err = s.Compact15m(ctx, w.id, w.start)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
