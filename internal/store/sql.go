package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"netwatch/internal/clock"
)

// sqlStore implements Store for both backends: SQLite and Postgres embed it.
// Every statement is written once. The dialect holds what differs.
type sqlStore struct {
	// Clock gives the time of a pause, a maintenance change, an edit and a
	// revoked token. It is the real clock until a test sets its own.
	Clock clock.Clock

	db *sql.DB
	c  conn // for a statement outside a transaction
	// mu serializes the transactions, so nothing changes between what one
	// reads and what it writes: two merges into one bucket, or a result that
	// arrives while its monitor is deleted. A single statement that such a
	// transaction could undo takes mu too. One daemon writes to a database, so
	// a lock in the process is enough.
	mu sync.Mutex
}

// open sets up the store on db and brings the schema up to date. It closes db
// when that fails.
func (s *sqlStore) open(db *sql.DB, d dialect) error {
	s.db, s.c, s.Clock = db, conn{db, d}, clock.NewReal()
	if err := s.Migrate(context.Background()); err != nil {
		_ = db.Close()
		return err
	}
	return nil
}

func (s *sqlStore) Close() error { return s.db.Close() }

// tx runs fn in one transaction. fn must use the conn it gets: SQLite has one
// connection, so a statement on s.c inside fn would wait for ever.
func (s *sqlStore) tx(ctx context.Context, fn func(c conn) error) error {
	if s.db == nil {
		return fn(s.c) // the store that InTx made: its transaction is open
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(conn{tx, s.c.d}); err != nil {
		return err
	}
	return tx.Commit()
}

// InTx runs fn in one transaction. fn must use the store it gets, and only
// before it returns.
func (s *sqlStore) InTx(ctx context.Context, fn func(Store) error) error {
	return s.tx(ctx, func(c conn) error { return fn(&sqlStore{Clock: s.Clock, c: c}) })
}

// dialect is what differs between the backends.
type dialect interface {
	// rewrite turns a statement into the backend's form.
	rewrite(q string) string
	// time returns the stored form of a UTC time.
	time(t time.Time) any
	// addColumn adds a column to a table of an older version that lacks it.
	addColumn(ctx context.Context, c conn, table, col, decl string) error
	// upgradeData rewrites the rows of an older version.
	upgradeData(ctx context.Context, c conn) error
}

// queryer is the part of *sql.DB and *sql.Tx that conn uses.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// conn runs statements on the database or in a transaction. A statement uses
// "?" for its arguments, COLLATE "C" wherever it sorts by text, and
// PostgreSQL's type names. Times are time.Time or *time.Time arguments.
type conn struct {
	q queryer
	d dialect
}

// exec runs a statement and returns the number of rows it changed.
func (c conn) exec(ctx context.Context, q string, args ...any) (int64, error) {
	res, err := c.q.ExecContext(ctx, c.d.rewrite(q), c.args(args)...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// found gives ErrNotFound when a statement changed no row.
func found(n int64, err error) error {
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (c conn) row(ctx context.Context, q string, args ...any) *sql.Row {
	return c.q.QueryRowContext(ctx, c.d.rewrite(q), c.args(args)...)
}

func (c conn) args(args []any) []any {
	for i, a := range args {
		switch v := a.(type) {
		case time.Time:
			args[i] = c.d.time(v.UTC())
		case *time.Time:
			args[i] = nil
			if v != nil {
				args[i] = c.d.time(v.UTC())
			}
		}
	}
	return args
}

// scanner is one row of a result: *sql.Row or *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

// list reads every row of a query with scan.
func list[T any](ctx context.Context, c conn, scan func(scanner) (T, error), q string, args ...any) ([]T, error) {
	rows, err := c.q.QueryContext(ctx, c.d.rewrite(q), c.args(args)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// scanFunc makes a function a sql.Scanner.
type scanFunc func(src any) error

func (f scanFunc) Scan(src any) error { return f(src) }

// nullTimeCol reads a time column, TEXT or TIMESTAMPTZ, in UTC. NULL gives nil.
func nullTimeCol(dst **time.Time) sql.Scanner {
	return scanFunc(func(src any) error {
		var t time.Time
		switch v := src.(type) {
		case nil:
			*dst = nil
			return nil
		case time.Time:
			t = v
		case string:
			var err error
			if t, err = time.Parse(time.RFC3339Nano, v); err != nil {
				return err
			}
		default:
			return fmt.Errorf("a time column holds a %T", src)
		}
		t = t.UTC()
		*dst = &t
		return nil
	})
}

// timeCol reads a time column as nullTimeCol does. NULL gives the zero time.
func timeCol(dst *time.Time) sql.Scanner {
	return scanFunc(func(src any) error {
		var t *time.Time
		if err := nullTimeCol(&t).Scan(src); err != nil || t == nil {
			return err
		}
		*dst = *t
		return nil
	})
}

// jsonText is the stored form of a list or a map.
func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// jsonCol reads a column that jsonText wrote. Text that is not JSON leaves dst
// empty, so one bad row does not stop the daemon.
func jsonCol(dst any) sql.Scanner {
	return scanFunc(func(src any) error {
		if s, ok := src.(string); ok {
			_ = json.Unmarshal([]byte(s), dst)
		}
		return nil
	})
}

// orDefault is the row limit of a list: 50 when the caller gives none.
func orDefault(limit int) int {
	if limit <= 0 {
		return 50
	}
	return limit
}
