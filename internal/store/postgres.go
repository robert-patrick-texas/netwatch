package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Postgres is the Store on a PostgreSQL database.
type Postgres struct{ sqlStore }

// maxConns keeps a flood of requests from taking every connection of a server
// that other applications use too.
const maxConns = 10

// sessionSettings ends the locks of a daemon that is gone, for example with its
// host: PostgreSQL can take hours to see that. A start that finds such locks
// waits for that long, and then says what is wrong.
const sessionSettings = `SET idle_in_transaction_session_timeout='60s'; SET lock_timeout='90s'`

// OpenPostgres opens a PostgreSQL database (e.g. postgres://netwatch:netwatch@127.0.0.1:5432/netwatch?sslmode=disable).
// The end of ctx stops the wait for a database that does not answer.
func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	db := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, sessionSettings)
		if err != nil {
			_ = c.Close(ctx)
		}
		return err
	}))
	db.SetMaxOpenConns(maxConns)
	p := &Postgres{}
	if err := p.open(ctx, db, pgDialect{}); err != nil {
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
