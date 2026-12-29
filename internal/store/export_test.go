package store

import (
	"context"
	"database/sql"

	"netwatch/internal/clock"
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

// Count returns the one number that q selects.
func (s *sqlStore) Count(ctx context.Context, q string, args ...any) (int, error) {
	var n int
	err := s.c.row(ctx, q, args...).Scan(&n)
	return n, err
}
