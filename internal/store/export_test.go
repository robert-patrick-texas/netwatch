package store

import (
	"context"
	"fmt"
)

// OutboxAttempts returns an outbox item's attempt count, also for an item that
// is dead-lettered, which no store method returns. For tests only.
func OutboxAttempts(ctx context.Context, st any, id string) (int, error) {
	var n int
	switch s := st.(type) {
	case *SQLite:
		err := s.db.QueryRowContext(ctx, `SELECT attempts FROM notify_outbox WHERE id=?`, id).Scan(&n)
		return n, err
	case *Postgres:
		err := s.db.QueryRowContext(ctx, `SELECT attempts FROM notify_outbox WHERE id=$1`, id).Scan(&n)
		return n, err
	}
	return 0, fmt.Errorf("unknown store %T", st)
}
