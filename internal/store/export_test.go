package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"netwatch/internal/clock"
	"netwatch/internal/domain"
)

// DB gives the tests the database under a store.
func (s *sqlStore) DB() *sql.DB { return s.db }

// SetClock sets the store's clock.
func (s *sqlStore) SetClock(c clock.Clock) { s.Clock = c }

// Exec runs a statement that no store method holds.
func (s *sqlStore) Exec(ctx context.Context, q string, args ...any) error {
	_, err := s.c.exec(ctx, q, args...)
	return err
}

// ExecTx runs a statement in a transaction, as a write of the store does.
func (s *sqlStore) ExecTx(ctx context.Context, q string) error {
	return s.tx(ctx, func(ctx context.Context, c conn) error {
		_, err := c.exec(ctx, q)
		return err
	})
}

// Count returns the one number that q selects.
func (s *sqlStore) Count(ctx context.Context, q string, args ...any) (int, error) {
	var n int
	err := s.c.row(ctx, q, args...).Scan(&n)
	return n, err
}

// MergeRollup adds b to the stored buckets, as ApplyObservation does for its bucket.
func (s *sqlStore) MergeRollup(ctx context.Context, b domain.LatencyBucket) error {
	return s.tx(ctx, func(ctx context.Context, c conn) error { return mergeWithWindow(ctx, c, b) })
}

func (s *sqlStore) Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error {
	return s.compact15m(ctx, id, t)
}

func (s *sqlStore) GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error) {
	return scanPage(s.c.row(ctx, `SELECT `+pageCols+` FROM status_pages WHERE slug=?`, slug))
}

// SetLimit changes the limit of a transaction for one test.
func SetLimit(t *testing.T, d time.Duration) {
	old := limit
	limit = d
	t.Cleanup(func() { limit = old })
}
