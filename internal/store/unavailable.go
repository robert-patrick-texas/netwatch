package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Unavailable reports whether err is about the database, not about the data of
// one write: it is down, locked, read-only, damaged, out of space, or too slow.
// The same write can succeed later. False is no proof that the data is bad. An
// error that this function does not know also gives false.
func Unavailable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		// These classes of SQLSTATE are about one statement and its data.
		// Every other class is about the server, the connection or a lock.
		switch pg.Code[:min(2, len(pg.Code))] {
		case "22", "23", "42", "44", "54", "P0":
			return false
		}
		return true
	}
	var lite *sqlite.Error
	if errors.As(err, &lite) {
		switch lite.Code() & 0xff { // the low byte is the primary code
		case sqlite3.SQLITE_ERROR, sqlite3.SQLITE_TOOBIG, sqlite3.SQLITE_CONSTRAINT, sqlite3.SQLITE_MISMATCH, sqlite3.SQLITE_RANGE:
			return false
		}
		return true
	}
	for _, target := range []error{context.Canceled, context.DeadlineExceeded, driver.ErrBadConn, sql.ErrConnDone, sql.ErrTxDone, io.EOF, io.ErrUnexpectedEOF} {
		if errors.Is(err, target) {
			return true
		}
	}
	var netErr net.Error
	var sysErr syscall.Errno
	var connErr *pgconn.ConnectError
	return errors.As(err, &netErr) || errors.As(err, &sysErr) || errors.As(err, &connErr) || pgconn.SafeToRetry(err)
}
