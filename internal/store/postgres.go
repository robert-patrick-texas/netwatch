package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Postgres is the Store on a PostgreSQL database.
type Postgres struct{ sqlStore }

// OpenPostgres opens a PostgreSQL database (e.g. postgres://netwatch:netwatch@127.0.0.1:5432/netwatch?sslmode=disable).
func OpenPostgres(dsn string) (*Postgres, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	p := &Postgres{}
	if err := p.open(db, pgDialect{}); err != nil {
		return nil, err
	}
	return p, nil
}

type pgDialect struct{}

// rewrite numbers the arguments: each "?" becomes $1, $2 and so on. No
// statement holds a "?" for any other purpose.
func (pgDialect) rewrite(q string) string {
	var b strings.Builder
	for n := 1; ; n++ {
		before, after, found := strings.Cut(q, "?")
		b.WriteString(before)
		if !found {
			return b.String()
		}
		b.WriteString("$" + strconv.Itoa(n))
		q = after
	}
}

func (pgDialect) time(t time.Time) any { return t }

func (pgDialect) addColumn(ctx context.Context, c conn, table, col, decl string) error {
	_, err := c.exec(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS `+col+` `+decl)
	return err
}

func (pgDialect) upgradeData(context.Context, conn) error { return nil }
