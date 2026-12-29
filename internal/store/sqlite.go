package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SQLite is the Store on a SQLite file.
type SQLite struct{ sqlStore }

// OpenSQLite opens the database file, and creates it when it is missing.
func OpenSQLite(path string) (*SQLite, error) {
	if err := keepPrivate(path); err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	// The settings belong to a connection, not to the file. In the DSN they
	// hold for each connection that database/sql opens, also a later one.
	// synchronous is FULL, as the spool drops a result that the database has:
	// with NORMAL, a power loss can take back the last transactions.
	dsn := "file:" + (&url.URL{Path: filepath.Clean(path)}).EscapedPath() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &SQLite{}
	if err := s.open(context.Background(), db, sqliteDialect{}); err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	return s, nil
}

// keepPrivate lets only the owner and the group read the database, whatever the
// mode of its directory: it holds passwords and API keys. SQLite gives the files
// that it makes beside a database the mode of the database.
func keepPrivate(path string) error {
	const mode = 0o640
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, mode)
	if err == nil {
		return f.Close()
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().Perm()&^mode != 0 {
			_ = os.Chmod(p, fi.Mode().Perm()&mode) // no reason to refuse a start: the file can be another user's
		}
	}
	return nil
}

// sqlTimeFormat is the text form of every time the SQLite backend stores.
// The width is fixed, so text order is time order, as in PostgreSQL.
// RFC3339Nano drops trailing zeros: "12:00:00.5Z" then sorts before "12:00:00Z".
const sqlTimeFormat = "2006-01-02T15:04:05.000000000Z07:00"

type sqliteDialect struct{}

// SQLite sorts text by its bytes, as COLLATE "C" does, and knows no "C".
var sqliteWords = strings.NewReplacer(` COLLATE "C"`, "",
	"TIMESTAMPTZ", "TEXT", "BOOLEAN", "INTEGER", "BIGINT", "INTEGER")

func (sqliteDialect) rewrite(q string) string { return sqliteWords.Replace(q) }

func (sqliteDialect) time(t time.Time) any { return t.Format(sqlTimeFormat) }

func (sqliteDialect) addColumn(ctx context.Context, c conn, table, col, decl string) error {
	var n int
	if err := c.row(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := c.exec(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col+` `+decl)
	return err
}

// sqliteSchemaVersion is kept in PRAGMA user_version.
// Version 1 rewrote the stored times in sqlTimeFormat.
const sqliteSchemaVersion = 1

// sqliteTimeColumns lists the columns that version 0 wrote times to.
var sqliteTimeColumns = []struct {
	table string
	cols  []string
}{
	{"hosts", []string{"created_at", "updated_at"}},
	{"endpoints", []string{"created_at", "updated_at"}},
	{"monitors", []string{"maintenance_until", "created_at", "updated_at"}},
	{"observations", []string{"scheduled_at", "started_at", "finished_at"}},
	{"alert_state", []string{"last_at", "updated_at"}},
	{"latency_buckets", []string{"start_at", "end_at"}},
	{"api_tokens", []string{"created_at", "revoked_at", "last_used_at"}},
	{"incidents", []string{"opened_at", "resolved_at"}},
	{"notify_channels", []string{"created_at"}},
	{"notify_outbox", []string{"next_attempt", "delivered_at", "created_at", "dead_lettered_at"}},
	{"status_pages", []string{"created_at", "updated_at"}},
}

// upgradeData rewrites times stored by older versions (RFC3339Nano, which drops
// trailing zeros) in sqlTimeFormat, once, then records the schema version.
func (sqliteDialect) upgradeData(ctx context.Context, c conn) error {
	var v int
	if err := c.row(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if v >= sqliteSchemaVersion {
		return nil
	}
	for _, tc := range sqliteTimeColumns {
		for _, col := range tc.cols {
			// "2006-01-02T15:04:05Z" (20 chars) up to 8 fraction digits (29 chars).
			q := `UPDATE ` + tc.table + ` SET ` + col + ` = CASE WHEN substr(` + col + `,20,1)='.'
 THEN substr(` + col + `,1,20) || substr(substr(` + col + `,21,length(` + col + `)-21) || '000000000',1,9) || 'Z'
 ELSE substr(` + col + `,1,19) || '.000000000Z' END
WHERE length(` + col + `) BETWEEN 20 AND 29 AND substr(` + col + `,-1)='Z' AND substr(` + col + `,11,1)='T'`
			if _, err := c.exec(ctx, q); err != nil {
				return fmt.Errorf("migrate %s.%s: %w", tc.table, col, err)
			}
		}
	}
	_, err := c.exec(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, sqliteSchemaVersion))
	return err
}
