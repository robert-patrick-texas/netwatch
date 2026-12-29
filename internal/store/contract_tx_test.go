package store_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"netwatch/internal/domain"
	"netwatch/internal/rollup"
	"netwatch/internal/store"
)

func TestTransactionContract(t *testing.T) {
	for _, b := range backends(t) {
		t.Run(b.name+"/all_or_nothing", func(t *testing.T) { caseAllOrNothing(t, b.open(t)) })
		t.Run(b.name+"/notices", func(t *testing.T) { caseNotices(t, b.open(t)) })
	}
}

// caseAllOrNothing stores one result with all that it changes, as the scheduler does.
func caseAllOrNothing(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	o := obsAt("o1", "m1", base)
	record := func(end error) error {
		return st.InTx(ctx, func(tx store.Store) error {
			s, e := rollup.Align1m(base)
			isNew, err := tx.ApplyObservationRollup(ctx, o, rollup.FromObservation("m1", s, e, o))
			if err != nil || !isNew {
				return fmt.Errorf("new=%v: %w", isNew, err)
			}
			must(t, tx.PutAlertState(ctx, domain.AlertState{MonitorID: "m1", State: domain.StateDown}))
			must(t, tx.OpenIncident(ctx, domain.Incident{ID: "i1", MonitorID: "m1", OpenedAt: base, State: domain.StateDown}))
			must(t, tx.EnqueueOutbox(ctx, domain.NotifyOutboxItem{ID: "n1", ChannelID: "c1", IncidentID: "i1", NextAttempt: base, CreatedAt: base}))
			if as, err := tx.GetAlertState(ctx, "m1"); err != nil || as.State != domain.StateDown {
				t.Errorf("the transaction does not see its own write: %+v %v", as, err)
			}
			return end
		})
	}
	rows := func(want int) {
		t.Helper()
		for _, table := range []string{"observations", "latency_buckets", "alert_state", "incidents", "notify_outbox"} {
			if n, err := st.Count(ctx, `SELECT count(*) FROM `+table); err != nil || n != want {
				t.Errorf("%s: %d rows (%v), want %d", table, n, err, want)
			}
		}
	}
	broken := errors.New("broken")
	if err := record(broken); !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the one of the function", err)
	}
	rows(0)
	must(t, record(nil))
	rows(1)
}

func caseNotices(t *testing.T, st fullStore) {
	has := func(id string) bool {
		t.Helper()
		ok, err := st.HasNotice(ctx, id)
		must(t, err)
		return ok
	}
	if has("i1") {
		t.Error("a notice before any is queued")
	}
	item := domain.NotifyOutboxItem{ID: "n1", ChannelID: "c1", IncidentID: "i1", Payload: "first", NextAttempt: base, CreatedAt: base}
	must(t, st.EnqueueOutbox(ctx, item))
	item.Payload = "second"
	must(t, st.EnqueueOutbox(ctx, item)) // the same event again
	due, err := st.ListDueOutbox(ctx, base, 10)
	must(t, err)
	if len(due) != 1 || due[0].Payload != "first" {
		t.Errorf("queue = %+v, want the first item only", due)
	}
	must(t, st.MarkOutboxDelivered(ctx, "n1", base))
	if !has("i1") || has("i2") {
		t.Errorf("i1 has a notice: %v, i2: %v; want true (also once sent) and false", has("i1"), has("i2"))
	}
}

func TestUnavailable(t *testing.T) {
	_, refused := store.OpenPostgres("host=127.0.0.1 port=1 user=x dbname=x connect_timeout=2")
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no server", refused, true},
		{"deadline", fmt.Errorf("apply: %w", context.DeadlineExceeded), true},
		{"connection lost", io.ErrUnexpectedEOF, true},
		{"network", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{"disk", fmt.Errorf("write: %w", syscall.ENOSPC), true},
		{"out of disk", &pgconn.PgError{Code: "53100"}, true},
		{"server stops", &pgconn.PgError{Code: "57P01"}, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, true},
		{"damaged data", &pgconn.PgError{Code: "XX001"}, true},
		{"not from a database", errors.New("no such thing"), false},
	}
	for _, c := range cases {
		if c.err == nil || store.Unavailable(c.err) != c.want {
			t.Errorf("%s: Unavailable(%v) = %v, want %v", c.name, c.err, !c.want, c.want)
		}
	}
}

// TestUnavailableOnRealSQLite makes each fault in a real database.
func TestUnavailableOnRealSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	open := func() *store.SQLite {
		s, err := store.OpenSQLite(path)
		must(t, err)
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	st, other := open(), open()
	seedMonitor(t, st, "m1")
	must(t, st.Exec(ctx, `PRAGMA busy_timeout=0`))
	n := 0
	write := func(msg string) error {
		n++
		o := obsAt(fmt.Sprint("o", n), "m1", base.Add(time.Duration(n)*time.Second))
		o.Message = msg
		return st.ApplyObservation(ctx, o)
	}
	must(t, write(""))
	check := func(name string, err error, want bool) {
		t.Helper()
		if err == nil || store.Unavailable(err) != want {
			t.Errorf("%s: Unavailable(%v) = %v, want %v", name, err, !want, want)
		}
	}

	check("a row that breaks a rule", st.Exec(ctx, `INSERT INTO monitors(id) VALUES('m1')`), false)

	must(t, other.Exec(ctx, `BEGIN IMMEDIATE`))
	check("locked", write(""), true)
	must(t, other.Exec(ctx, `ROLLBACK`))

	must(t, st.Exec(ctx, `PRAGMA query_only=1`))
	check("read-only", write(""), true)
	must(t, st.Exec(ctx, `PRAGMA query_only=0`))

	pages, err := st.Count(ctx, `PRAGMA page_count`)
	must(t, err)
	must(t, st.Exec(ctx, fmt.Sprintf(`PRAGMA max_page_count=%d`, pages)))
	check("full", write(strings.Repeat("x", 1<<16)), true)
	must(t, write("")) // a small row still fits: other writes that work do not prove that there is room
}

// TestUnavailableOnRealPostgres does the same on the server of NETWATCH_TEST_PG_DSN.
func TestUnavailableOnRealPostgres(t *testing.T) {
	st := backends(t)[1].open(t) // skips when there is no server
	seedMonitor(t, st, "m1")
	check := func(name string, err error, want bool) {
		t.Helper()
		if err == nil || store.Unavailable(err) != want {
			t.Errorf("%s: Unavailable(%v) = %v, want %v", name, err, !want, want)
		}
	}
	o := obsAt("o1", "m1", base)
	o.Message = "a\x00b"
	check("a text that PostgreSQL cannot hold", st.ApplyObservation(ctx, o), false)
	o.Message = ""
	// One statement at a time runs here, so the pool keeps using one connection.
	must(t, st.Exec(ctx, `SET default_transaction_read_only=on`))
	check("read-only", st.ApplyObservation(ctx, o), true)
	must(t, st.Exec(ctx, `SET default_transaction_read_only=off`))
	must(t, st.Exec(ctx, `SET statement_timeout='1ms'`))
	check("too slow", st.Exec(ctx, `SELECT pg_sleep(1)`), true)
	must(t, st.Exec(ctx, `SET statement_timeout=0`))
	must(t, st.ApplyObservation(ctx, o))
}
