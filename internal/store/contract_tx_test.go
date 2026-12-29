package store_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"netwatch/internal/domain"
	"netwatch/internal/store"
)

func TestTransactionContract(t *testing.T) {
	for _, b := range backends(t) {
		t.Run(b.name+"/all_or_nothing", func(t *testing.T) { caseAllOrNothing(t, b.open(t)) })
		t.Run(b.name+"/notices", func(t *testing.T) { caseNotices(t, b.open(t)) })
		t.Run(b.name+"/wait_ends_with_the_context", func(t *testing.T) { caseWaitEnds(t, b.open(t)) })
		t.Run(b.name+"/no_statement_runs_for_ever", func(t *testing.T) { caseStatementEnds(t, b.open(t)) })
	}
}

// caseWaitEnds holds a transaction open, as one does that meets a database that
// hangs. A result has a deadline, and must not wait for longer.
func caseWaitEnds(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	open, release, done := make(chan struct{}), make(chan struct{}), make(chan error)
	go func() {
		done <- st.InTx(ctx, func(store.Store) error { close(open); <-release; return nil })
	}()
	<-open
	stored := make(chan error, 1)
	go func() {
		short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		_, err := st.ApplyObservation(short, obsAt("o1", "m1", base))
		stored <- err
	}()
	select {
	case err := <-stored:
		if !errors.Is(err, context.DeadlineExceeded) || !store.Unavailable(err) {
			t.Errorf("err = %v, want a deadline, which counts as a fault of the database", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the write waits for the other one with no end")
	}
	close(release)
	must(t, <-done)
	apply(t, st, obsAt("o1", "m1", base)) // the lock is free again
}

// caseStatementEnds runs statements that take many seconds. The caller sets no
// deadline, or one that is far away.
func caseStatementEnds(t *testing.T, st fullStore) {
	store.SetLimit(t, 50*time.Millisecond)
	const slow = `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<30000000) SELECT count(*) FROM r`
	far, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	for name, run := range map[string]func() error{
		"read":        func() error { _, err := st.Count(ctx, slow); return err },
		"write":       func() error { return st.Exec(ctx, `UPDATE groups SET name=(`+slow+`)`) },
		"transaction": func() error { return st.ExecTx(far, `UPDATE groups SET name=(`+slow+`)`) },
	} {
		must(t, st.UpsertGroup(far, domain.Group{ID: "g1", Name: "root"}))
		ended := make(chan error, 1)
		go func() { ended <- run() }()
		select {
		case err := <-ended:
			if err == nil || !store.Unavailable(err) {
				t.Errorf("%s: err = %v, want a fault of the database", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: still runs", name)
		}
	}
	if _, err := st.ListGroups(far); err != nil {
		t.Errorf("after that: %v", err)
	}
}

// caseAllOrNothing stores one result with all that it changes, as the scheduler does.
func caseAllOrNothing(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	o := obsAt("o1", "m1", base)
	record := func(end error) error {
		return st.InTx(ctx, func(tx store.Store) error {
			isNew, err := tx.ApplyObservation(ctx, o)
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
	last := func(incident, want string) {
		t.Helper()
		if got, err := st.LastNotice(ctx, incident); err != nil || got != want {
			t.Errorf("last notice of %s = %q, %v; want %q", incident, got, err, want)
		}
	}
	due := func(limit int, want ...string) {
		t.Helper()
		items, err := st.ListDueOutbox(ctx, base.Add(time.Hour), limit)
		must(t, err)
		got := []string{}
		for _, it := range items {
			got = append(got, it.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("due = %q, want %q", got, want)
		}
	}
	put := func(id, channel, incident string, created time.Duration) {
		t.Helper()
		must(t, st.EnqueueOutbox(ctx, domain.NotifyOutboxItem{ID: id, ChannelID: channel, IncidentID: incident,
			Payload: "payload of " + id, NextAttempt: base.Add(created), CreatedAt: base.Add(created)}))
	}
	last("i1", "")
	put("start", "c1", "i1", 0)
	must(t, st.EnqueueOutbox(ctx, domain.NotifyOutboxItem{ID: "start", ChannelID: "c1", IncidentID: "i1", Payload: "the same event again", CreatedAt: base}))
	last("i1", "payload of start")

	// The end waits for the start, on the same channel only.
	put("end", "c1", "i1", time.Minute)
	put("end-2", "c2", "i1", time.Minute)
	put("other", "c1", "i2", 2*time.Minute)
	last("i1", "payload of end")
	due(10, "start", "end-2", "other")
	due(1, "start", "end-2") // the limit is for each channel
	must(t, st.MarkOutboxRetry(ctx, "start", 1, base.Add(2*time.Hour), "boom"))
	due(10, "end-2", "other")
	must(t, st.MarkOutboxDelivered(ctx, "start", base))
	due(10, "end", "end-2", "other")
	last("i1", "payload of end")

	put("start-3", "c1", "i3", 0)
	put("end-3", "c1", "i3", 3*time.Minute)
	due(10, "start-3", "end", "end-2", "other")
	must(t, st.MarkOutboxDeadLetter(ctx, "start-3", base, "gave up")) // nothing more to wait for
	due(10, "end", "end-2", "other", "end-3")

	put("restart-1", "c3", "", 0) // these two have nothing to do with each other
	put("restart-2", "c3", "", time.Minute)
	due(1, "restart-1", "end", "end-2")
	must(t, st.MarkOutboxRetry(ctx, "restart-1", 1, base.Add(2*time.Hour), "boom"))
	due(1, "end", "end-2", "restart-2")
}

func TestUnavailable(t *testing.T) {
	_, refused := store.OpenPostgres(ctx, "host=127.0.0.1 port=1 user=x dbname=x connect_timeout=2")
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
		_, err := st.ApplyObservation(ctx, o)
		return err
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
	write := func(msg string) error {
		o := obsAt("o1", "m1", base)
		o.Message = msg
		_, err := st.ApplyObservation(ctx, o)
		return err
	}
	check("a text that PostgreSQL cannot hold", write("a\x00b"), false)
	// One statement at a time runs here, so the pool keeps using one connection.
	must(t, st.Exec(ctx, `SET default_transaction_read_only=on`))
	check("read-only", write(""), true)
	must(t, st.Exec(ctx, `SET default_transaction_read_only=off`))
	must(t, st.Exec(ctx, `SET statement_timeout='1ms'`))
	check("too slow", st.Exec(ctx, `SELECT pg_sleep(1)`), true)
	must(t, st.Exec(ctx, `SET statement_timeout=0`))
	must(t, write(""))
}

// TestPostgresOpen checks what each connection asks of the server, and that a
// start can be stopped while the locks of another session hold it up.
func TestPostgresOpen(t *testing.T) {
	dsn := os.Getenv("NETWATCH_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NETWATCH_TEST_PG_DSN not set")
	}
	dsn = pgTestDatabase(t, dsn)
	st, err := store.OpenPostgres(ctx, dsn)
	must(t, err)
	defer st.Close()
	if n := st.DB().Stats().MaxOpenConnections; n < 1 || n > 20 {
		t.Errorf("up to %d connections (0 is no limit): the server has other users", n)
	}
	for name, want := range map[string]string{"idle_in_transaction_session_timeout": "1min", "lock_timeout": "90s"} {
		var got string
		must(t, st.DB().QueryRow(`SHOW `+name).Scan(&got))
		if got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}

	tx, err := st.DB().Begin()
	must(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`LOCK TABLE observations IN ACCESS EXCLUSIVE MODE`)
	must(t, err)
	start, stop := context.WithCancel(ctx)
	opened := make(chan error, 1)
	go func() { _, err := store.OpenPostgres(start, dsn); opened <- err }()
	for n := 0; n == 0; time.Sleep(5 * time.Millisecond) { // until the start waits for the lock
		must(t, tx.QueryRow(`SELECT count(*) FROM pg_locks WHERE relation='observations'::regclass AND NOT granted`).Scan(&n))
		select {
		case err := <-opened:
			t.Fatalf("the start does not wait: %v", err)
		default:
		}
	}
	stop()
	select {
	case err := <-opened:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the start does not stop")
	}
}
