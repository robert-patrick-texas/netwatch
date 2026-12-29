package store

import (
	"database/sql"
	"errors"
)

// Errors that callers test with errors.Is. Both backends return them.
var (
	// ErrNotFound means that no row has the given ID.
	ErrNotFound = errors.New("not found")
	// ErrNoMonitor means that an observation names a monitor that no longer
	// exists. It can never be stored, so the caller drops it.
	ErrNoMonitor = errors.New("the monitor no longer exists")
	// ErrGroupInUse means that a group still holds monitors or groups.
	ErrGroupInUse = errors.New("the group still holds monitors or groups")
)

// IsNotFound reports that the store has no such row. Some reads still return
// database/sql's own error for that.
func IsNotFound(err error) bool {
	return errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows)
}
