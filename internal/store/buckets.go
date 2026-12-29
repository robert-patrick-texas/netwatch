package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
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

// compact15m builds the 15m bucket that starts at start from its 1m buckets.
func (s *sqlStore) compact15m(ctx context.Context, id domain.MonitorID, start time.Time) error {
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		start, end := rollup.Align15m(start)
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
// Before it deletes 1m buckets, it builds each 15m bucket that is missing. So a
// downtime longer than the 1m retention loses no 15m history.
func (s *sqlStore) PurgeRetention(ctx context.Context, now time.Time) error {
	if _, err := s.c.exec(ctx, `DELETE FROM observations WHERE finished_at < ?`, now.Add(-domain.RawRetention)); err != nil {
		return err
	}
	// A window that ended less than 2 minutes ago can still get a late result.
	open, _ := rollup.Align15m(now.Add(-2 * time.Minute))
	if err := s.compactMissing(ctx, open); err != nil {
		return err
	}
	const purgeBuckets = `DELETE FROM latency_buckets WHERE kind=? AND start_at < ?`
	if _, err := s.c.exec(ctx, purgeBuckets, domain.Bucket1m, now.Add(-domain.Bucket1mRetain)); err != nil {
		return err
	}
	cut15m := now.Add(-domain.Bucket15mRetain)
	if _, err := s.c.exec(ctx, purgeBuckets, domain.Bucket15m, cut15m); err != nil {
		return err
	}
	_, err := s.c.exec(ctx, `DELETE FROM monitor_exclusions WHERE end_at < ?`, cut15m)
	return err
}

// compactMissing builds the 15m bucket of each window before open that has 1m
// buckets and no 15m bucket. It leaves one that is there alone: some of its 1m
// buckets may be gone. It takes one monitor at a time, and reads the times only.
func (s *sqlStore) compactMissing(ctx context.Context, open time.Time) error {
	monitors, err := list(ctx, s.c, func(r scanner) (id domain.MonitorID, err error) {
		err = r.Scan(&id)
		return id, err
	}, `SELECT id FROM monitors ORDER BY id COLLATE "C"`)
	if err != nil {
		return err
	}
	for _, id := range monitors {
		ones, err := bucketStarts(ctx, s.c, id, domain.Bucket1m, time.Time{}, open)
		if err != nil {
			return err
		}
		if len(ones) == 0 {
			continue
		}
		for i, t := range ones {
			ones[i], _ = rollup.Align15m(t)
		}
		windows := slices.Compact(ones)
		built, err := bucketStarts(ctx, s.c, id, domain.Bucket15m, windows[0], open)
		if err != nil {
			return err
		}
		for _, w := range windows {
			if _, ok := slices.BinarySearchFunc(built, w, time.Time.Compare); ok {
				continue
			}
			if err := s.compact15m(ctx, id, w); err != nil {
				return err
			}
		}
	}
	return nil
}

// bucketStarts returns the starts of a monitor's buckets in [from, to), in order.
func bucketStarts(ctx context.Context, c conn, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]time.Time, error) {
	return list(ctx, c, func(r scanner) (t time.Time, err error) {
		err = r.Scan(timeCol(&t))
		return t, err
	}, `SELECT start_at FROM latency_buckets WHERE monitor_id=? AND kind=? AND start_at>=? AND start_at<? ORDER BY start_at`, id, kind, from, to)
}
