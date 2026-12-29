package schedule_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
	"netwatch/internal/probe"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

var (
	bg = context.Background()
	t0 = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	errDown    = driver.ErrBadConn                       // the database is at fault
	errRefused = errors.New("value too long for column") // the record is at fault
)

// faults says which store calls fail. It is shared by a faultStore and its
// transactions.
type faults struct {
	mu   sync.Mutex
	call func(method string, m domain.MonitorID) error
}

func (f *faults) set(call func(method string, m domain.MonitorID) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call = call
}

func (f *faults) at(method string, m domain.MonitorID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.call == nil {
		return nil
	}
	return f.call(method, m)
}

// every fails each call with err, as a database that is down does.
func every(err error) func(string, domain.MonitorID) error {
	return func(string, domain.MonitorID) error { return err }
}

// on fails the calls of one method. on("commit") fails the end of a
// transaction, and on("committed") loses the answer after the end.
func on(method string, err error) func(string, domain.MonitorID) error {
	return func(m string, _ domain.MonitorID) error {
		if m == method {
			return err
		}
		return nil
	}
}

// refuse fails each result of one monitor.
func refuse(id domain.MonitorID, err error) func(string, domain.MonitorID) error {
	return func(method string, m domain.MonitorID) error {
		if m == id && method == "ApplyObservation" {
			return err
		}
		return nil
	}
}

// faultStore is a store that fails on demand. The reads before a check now do
// not fail: that check stands for one of the schedule, which needs no read.
type faultStore struct {
	store.Store
	f *faults
}

func (s faultStore) InTx(ctx context.Context, fn func(store.Store) error) error {
	if err := s.f.at("begin", ""); err != nil {
		return err
	}
	err := s.Store.InTx(ctx, func(tx store.Store) error {
		if err := fn(faultStore{tx, s.f}); err != nil {
			return err
		}
		return s.f.at("commit", "")
	})
	if err != nil {
		return err
	}
	return s.f.at("committed", "")
}

func (s faultStore) ListMonitors(ctx context.Context) ([]domain.Monitor, error) {
	if err := s.f.at("ListMonitors", ""); err != nil {
		return nil, err
	}
	return s.Store.ListMonitors(ctx)
}

func (s faultStore) ApplyObservation(ctx context.Context, obs domain.Observation) (bool, error) {
	if err := s.f.at("ApplyObservation", obs.MonitorID); err != nil {
		return false, err
	}
	return s.Store.ApplyObservation(ctx, obs)
}

func (s faultStore) GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error) {
	if err := s.f.at("GetAlertState", id); err != nil {
		return domain.AlertState{}, err
	}
	return s.Store.GetAlertState(ctx, id)
}

func (s faultStore) PutAlertState(ctx context.Context, st domain.AlertState) error {
	if err := s.f.at("PutAlertState", st.MonitorID); err != nil {
		return err
	}
	return s.Store.PutAlertState(ctx, st)
}

func (s faultStore) FindOpenIncident(ctx context.Context, id domain.MonitorID) (domain.Incident, error) {
	if err := s.f.at("FindOpenIncident", id); err != nil {
		return domain.Incident{}, err
	}
	return s.Store.FindOpenIncident(ctx, id)
}

func (s faultStore) OpenIncident(ctx context.Context, inc domain.Incident) error {
	if err := s.f.at("OpenIncident", inc.MonitorID); err != nil {
		return err
	}
	return s.Store.OpenIncident(ctx, inc)
}

func (s faultStore) EnqueueOutbox(ctx context.Context, it domain.NotifyOutboxItem) error {
	if err := s.f.at("EnqueueOutbox", ""); err != nil {
		return err
	}
	return s.Store.EnqueueOutbox(ctx, it)
}

// scripted is a probe that returns the outcome of the moment.
type scripted struct {
	mu      sync.Mutex
	outcome domain.Outcome
	message string
}

func (p *scripted) Type() domain.CheckType { return domain.CheckTCP }

func (p *scripted) Check(context.Context, domain.MonitorSpec) (domain.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return domain.Observation{Outcome: p.outcome, Message: p.message, Sent: 1}, nil // the scheduler's clock sets the times
}

// rig is a collector as the daemon wires it, on a store that can fail.
type rig struct {
	t     *testing.T
	dir   string // of the spool
	db    *sql.DB
	clk   *clock.Fake
	st    *store.SQLite
	f     *faults
	sp    *spool.Spool
	probe *scripted
	sched *schedule.Scheduler
	svc   *app.Service
}

const (
	good = domain.OutcomeOK
	fail = domain.OutcomeFail

	// refusedLong is the time after which a refused result no longer holds the newer ones.
	refusedLong = 10 * time.Minute
)

func newRig(t *testing.T, monitors ...domain.MonitorID) *rig {
	t.Helper()
	t.Parallel() // a rig shares nothing, and these are the slowest tests
	path := filepath.Join(t.TempDir(), "t.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &rig{t: t, db: db, clk: clock.NewFake(t0), st: st, f: &faults{}, probe: &scripted{}}
	st.Clock = r.clk
	for _, id := range monitors {
		ep := domain.Endpoint{ID: domain.EndpointID("e-" + id), HostID: "h", Target: "192.0.2.10:80"}
		r.must(st.UpsertEndpoint(bg, ep))
		r.must(st.UpsertMonitor(bg, domain.Monitor{ID: id, EndpointID: ep.ID, PrimaryGroup: "root", Name: string(id),
			Type: domain.CheckTCP, IntervalNs: int64(10 * time.Second), FailThreshold: 3, RecoverThreshold: 2}))
	}
	r.must(st.UpsertNotifyChannel(bg, domain.NotifyChannel{ID: "c1", Name: "c1", Type: "webhook", Enabled: true}))
	r.start(t.TempDir())
	return r
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) start(dir string) {
	r.t.Helper()
	sp, err := spool.Open(dir, &spool.Options{SyncEvery: time.Hour})
	r.must(err)
	r.t.Cleanup(func() { _ = sp.Close() })
	r.dir, r.sp = dir, sp
	r.sched = schedule.New(faultStore{r.st, r.f}, sp, probe.NewRegistry(r.probe), r.clk, 4, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.svc = &app.Service{Store: faultStore{r.st, r.f}, Spool: sp, Scheduler: r.sched, Clock: r.clk}
	r.sched.OnStateChange = r.svc.HandleStateChange
}

// restart goes on with the spool as a killed daemon leaves it. The database works again.
func (r *rig) restart() {
	r.t.Helper()
	dir := r.t.TempDir()
	r.must(os.CopyFS(dir, os.DirFS(r.dir)))
	r.f.set(nil)
	r.start(dir)
}

// check runs one check of a monitor, 10 seconds after the last one, and
// returns the time of its result.
func (r *rig) check(id domain.MonitorID, out domain.Outcome) (time.Time, error) {
	r.probe.mu.Lock()
	r.probe.outcome = out
	r.probe.mu.Unlock()
	r.clk.Advance(10 * time.Second)
	_, err := r.sched.RunOnce(bg, id)
	return r.clk.Now(), err
}

// stored runs checks whose results must reach the store.
func (r *rig) stored(id domain.MonitorID, outs ...domain.Outcome) (at []time.Time) {
	r.t.Helper()
	for i, out := range outs {
		when, err := r.check(id, out)
		if err != nil {
			r.t.Fatalf("check %d of %s: %v", i, id, err)
		}
		at = append(at, when)
	}
	return at
}

// kept runs checks whose results must stay in the spool.
func (r *rig) kept(id domain.MonitorID, outs ...domain.Outcome) (at []time.Time) {
	r.t.Helper()
	for i, out := range outs {
		when, err := r.check(id, out)
		if err == nil {
			r.t.Fatalf("check %d of %s: stored, want it in the spool", i, id)
		}
		at = append(at, when)
	}
	return at
}

func (r *rig) state(id domain.MonitorID) domain.AlertState {
	r.t.Helper()
	st, err := r.st.GetAlertState(bg, id)
	r.must(err)
	return st
}

// incidents returns the monitor's incidents, oldest first.
func (r *rig) incidents(id domain.MonitorID) []domain.Incident {
	r.t.Helper()
	list, err := r.st.ListIncidents(bg, id, 100)
	r.must(err)
	slices.Reverse(list)
	return list
}

// notices returns "event monitor time" for each queued notice, in time order.
func (r *rig) notices() []string {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT payload FROM notify_outbox ORDER BY id`)
	r.must(err)
	defer rows.Close()
	var ps []notify.Payload
	for rows.Next() {
		var text string
		r.must(rows.Scan(&text))
		var p notify.Payload
		r.must(json.Unmarshal([]byte(text), &p))
		ps = append(ps, p)
	}
	r.must(rows.Err())
	slices.SortStableFunc(ps, func(a, b notify.Payload) int { return a.At.Compare(b.At) })
	out := []string{}
	for _, p := range ps {
		out = append(out, note(p.Event, p.Monitor, p.At))
	}
	return out
}

func note(event, monitor string, at time.Time) string {
	return fmt.Sprintf("%s %s %s", event, monitor, at.Format(time.TimeOnly))
}

func (r *rig) wantNotices(want ...string) {
	r.t.Helper()
	if got := r.notices(); !slices.Equal(got, want) {
		r.t.Fatalf("notices = %q, want %q", got, want)
	}
}

// wantCount checks that n results of the monitor are stored, each once, and
// that nothing waits.
func (r *rig) wantCount(id domain.MonitorID, n int) {
	r.t.Helper()
	obs, err := r.st.ListObservations(bg, id, 10_000)
	r.must(err)
	bs, err := r.st.ListBuckets(bg, id, domain.Bucket1m, t0.Add(-time.Hour), r.clk.Now().Add(time.Hour))
	r.must(err)
	var samples int64
	for _, b := range bs {
		samples += b.SampleCount
	}
	if len(obs) != n || samples != int64(n) || r.sp.Pending() != 0 {
		r.t.Fatalf("%s: %d rows, %d samples, %d waiting; want %d, %d, 0", id, len(obs), samples, r.sp.Pending(), n, n)
	}
}

func TestOutageOfADownTargetOpensItsIncident(t *testing.T) {
	r := newRig(t, "m1")
	r.stored("m1", good)
	r.f.set(every(errDown))
	at := r.kept("m1", fail, fail, fail, fail)
	r.sched.Replay(bg) // the database is still down
	if r.sp.Pending() != 4 {
		t.Fatalf("%d results wait, want 4", r.sp.Pending())
	}
	r.f.set(nil)
	// The newest result must not pass the older ones.
	at = append(at, r.kept("m1", fail)...)
	if st := r.state("m1"); st.State != domain.StateHealthy {
		t.Fatalf("a new result went ahead of the old ones: %+v", st)
	}
	r.sched.Replay(bg)

	r.wantCount("m1", 6)
	if st := r.state("m1"); st.State != domain.StateDown || st.ConsecutiveFail != 5 || !st.LastAt.Equal(at[4]) {
		t.Fatalf("state = %+v, want down after 5 failures", st)
	}
	incs := r.incidents("m1")
	if len(incs) != 1 || !incs[0].OpenedAt.Equal(at[2]) || incs[0].ResolvedAt != nil {
		t.Fatalf("incidents = %+v, want one, open since the third failure at %v", incs, at[2])
	}
	r.wantNotices(note("open", "m1", at[2]))

	r.stored("m1", fail) // live again, and nobody hears of it twice
	r.wantNotices(note("open", "m1", at[2]))
}

func TestOutageOfARecoveredTargetIsHistoryOnly(t *testing.T) {
	r := newRig(t, "m1")
	r.stored("m1", good)
	r.f.set(every(errDown))
	at := r.kept("m1", fail, fail, fail, good, good, fail, fail, fail, good, good)
	r.f.set(nil)
	r.sched.Replay(bg)

	r.wantCount("m1", 11)
	incs := r.incidents("m1")
	if len(incs) != 2 ||
		!incs[0].OpenedAt.Equal(at[2]) || incs[0].ResolvedAt == nil || !incs[0].ResolvedAt.Equal(at[4]) ||
		!incs[1].OpenedAt.Equal(at[7]) || incs[1].ResolvedAt == nil || !incs[1].ResolvedAt.Equal(at[9]) {
		t.Fatalf("incidents = %+v, want two with the times of the results %v", incs, at)
	}
	r.wantNotices()
}

// TestOutageEndsAKnownIncident starts with an incident that people heard of.
func TestOutageEndsAKnownIncident(t *testing.T) {
	r := newRig(t, "m1", "m2")
	first := r.stored("m1", fail, fail, fail)[2]
	second := r.stored("m2", fail, fail, fail)[2]
	r.f.set(every(errDown))
	at1 := r.kept("m1", good, good)
	at2 := r.kept("m2", good, good, fail, fail, fail, good, good, fail, fail, fail)
	r.f.set(nil)
	r.sched.Replay(bg)
	// m1 is up again. m2 is down again, after an incident that nobody needs to hear of.
	r.wantNotices(
		note("open", "m1", first), note("open", "m2", second),
		note("resolve", "m1", at1[1]), note("resolve", "m2", at2[1]),
		note("open", "m2", at2[9]),
	)
}

// TestDegradedTargetGoesDownInAnOutage has an incident that people heard of as
// degraded. They hear once more: that the target is down.
func TestDegradedTargetGoesDownInAnOutage(t *testing.T) {
	const degraded = domain.OutcomeDegraded
	r := newRig(t, "m1", "m2")
	first := r.stored("m1", good, degraded)[1]
	live := r.stored("m1", fail, fail, fail, fail)[2]
	want := []string{note("open", "m1", first), note("open", "m1", live)}
	r.wantNotices(want...)
	if incs := r.incidents("m1"); len(incs) != 1 || incs[0].State != domain.StateDown || !incs[0].OpenedAt.Equal(first) {
		t.Fatalf("incidents = %+v, want one that is down, open since %v", incs, first)
	}

	want = append(want, note("open", "m2", r.stored("m2", good, degraded)[1]))
	r.f.set(every(errDown))
	at := r.kept("m2", fail, fail, fail, fail, fail)
	r.f.set(nil)
	r.sched.Replay(bg)
	r.wantNotices(append(want, note("open", "m2", at[4]))...)
}

// TestCrashAtEachStepCountsOnce kills the daemon at each step of the result
// that takes a monitor down: a new result, and one that waited in the spool.
func TestCrashAtEachStepCountsOnce(t *testing.T) {
	steps := []string{"begin", "ApplyObservation", "GetAlertState", "PutAlertState", "FindOpenIncident",
		"OpenIncident", "EnqueueOutbox", "commit", "committed"}
	for _, step := range steps {
		for _, waited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/waited=%v", step, waited), func(t *testing.T) {
				r := newRig(t, "m1")
				r.stored("m1", good, fail, fail)
				var at time.Time
				if waited {
					r.f.set(every(errDown))
					at = r.kept("m1", fail)[0]
					r.f.set(on(step, errDown))
					r.sched.Replay(bg)
				} else {
					r.f.set(on(step, errDown))
					at = r.kept("m1", fail)[0]
				}
				if r.sp.Pending() != 1 {
					t.Fatalf("%d results wait, want 1", r.sp.Pending())
				}
				r.restart()
				r.sched.Replay(bg)
				r.wantCount("m1", 4)
				if st := r.state("m1"); st.State != domain.StateDown || st.ConsecutiveFail != 3 {
					t.Fatalf("state = %+v, want down after 3 failures", st)
				}
				if incs := r.incidents("m1"); len(incs) != 1 || !incs[0].OpenedAt.Equal(at) {
					t.Fatalf("incidents = %+v, want one at %v", incs, at)
				}
				r.wantNotices(note("open", "m1", at))
			})
		}
	}
}

// TestCrashBeforeTheCheckpointCountsOnce kills the daemon after it stored the
// results, and before the spool wrote that down. All of them come back.
func TestCrashBeforeTheCheckpointCountsOnce(t *testing.T) {
	r := newRig(t, "m1")
	at := r.stored("m1", good, fail, fail, fail, fail)
	r.restart()
	if r.sp.Pending() != 5 {
		t.Fatalf("%d results came back, want 5", r.sp.Pending())
	}
	r.sched.Replay(bg)
	r.wantCount("m1", 5)
	if st := r.state("m1"); st.ConsecutiveFail != 4 {
		t.Fatalf("state = %+v, want 4 failures", st)
	}
	r.wantNotices(note("open", "m1", at[3]))
}

func TestStateReadFaultIsNotARecovery(t *testing.T) {
	r := newRig(t, "m1")
	r.stored("m1", fail, fail, fail)
	r.f.set(on("GetAlertState", errDown))
	r.kept("m1", good)
	r.f.set(nil)
	r.sched.Replay(bg)
	if st := r.state("m1"); st.State != domain.StateDown || st.ConsecutiveOK != 1 {
		t.Fatalf("state = %+v, want down with one OK", st)
	}
}

// pass moves the clock by one replay period and looks at the spool again.
func (r *rig) pass() {
	r.clk.Advance(10 * time.Second)
	r.sched.Replay(bg)
}

// TestRefusedResultIsSetAside gives the database one record that it never
// takes. The other monitor's results are the proof that the database works.
func TestRefusedResultIsSetAside(t *testing.T) {
	r := newRig(t, "bad", "ok")
	r.stored("bad", good)
	r.f.set(refuse("bad", errRefused))
	r.kept("bad", fail)
	r.f.set(func(method string, m domain.MonitorID) error { // from now on, only that record is refused
		if method == "ApplyObservation" && m == "bad" && r.sp.Checkpoint().Rejected == 0 {
			return errRefused
		}
		return nil
	})
	r.sched.Replay(bg)
	began := r.clk.Now()
	for r.clk.Now().Sub(began) < 9*time.Minute {
		r.stored("ok", good)
		r.kept("bad", good)
		r.pass()
	}
	if got := r.sp.Checkpoint(); got.Rejected != 0 || got.Seq != 1 {
		t.Fatalf("checkpoint after 9 minutes = %+v, want it to hold", got)
	}
	r.stored("ok", good)
	r.clk.Advance(time.Minute)
	r.pass()
	if got := r.sp.Checkpoint(); got.Rejected != 1 || r.sp.Pending() != 0 {
		t.Fatalf("checkpoint = %+v with %d waiting, want one set aside and none waiting", got, r.sp.Pending())
	}
	// The results behind it count, in order. The refused one does not.
	if st := r.state("bad"); st.State != domain.StateHealthy || st.ConsecutiveFail != 0 {
		t.Fatalf("state = %+v", st)
	}
	b, err := os.ReadFile(filepath.Join(r.dir, "rejected.jsonl"))
	r.must(err)
	var line struct {
		Error       string             `json:"error"`
		Observation domain.Observation `json:"observation"`
	}
	r.must(json.Unmarshal(b, &line))
	if line.Error != errRefused.Error() || line.Observation.MonitorID != "bad" || line.Observation.Outcome != fail {
		t.Fatalf("rejected.jsonl = %s", b)
	}
	r.restart()
	if h := r.svc.Health(bg); h["spool_rejected"] != uint64(1) {
		t.Fatalf("health after a restart: spool_rejected = %v, want 1", h["spool_rejected"])
	}
}

// TestRefusedResultOfTheOnlyMonitor has no other monitor for the proof: the
// newer results of the same monitor give it.
func TestRefusedResultOfTheOnlyMonitor(t *testing.T) {
	r := newRig(t, "m1")
	r.f.set(refuse("m1", errRefused))
	r.kept("m1", fail)
	id := r.sp.Waiting()[0].ID
	r.f.set(nil)
	bad := refusing{faultStore{r.st, r.f}, id}
	r.sched.Store = bad
	for range 90 { // 15 minutes, at one check and one look each 10 seconds
		_, _ = r.check("m1", good)
		r.sched.Replay(bg)
	}
	if got := r.sp.Checkpoint(); got.Rejected != 1 || r.sp.Pending() != 0 || got.Seq != 91 {
		t.Fatalf("checkpoint = %+v with %d waiting, want one set aside and none waiting", got, r.sp.Pending())
	}
	r.wantCount("m1", 90)
}

// TestOldResultDoesNotTurnTheStateBack lets newer results pass a refused one,
// and then the database takes it after all.
func TestOldResultDoesNotTurnTheStateBack(t *testing.T) {
	r := newRig(t, "m1")
	r.stored("m1", fail, fail, fail)
	r.f.set(refuse("m1", errRefused))
	r.kept("m1", good) // would be the first of the two that a recovery needs
	r.f.set(nil)
	r.sched.Store = refusing{faultStore{r.st, r.f}, r.sp.Waiting()[0].ID}
	r.sched.Replay(bg)
	r.clk.Advance(refusedLong)
	r.kept("m1", fail)
	r.sched.Replay(bg)
	if st := r.state("m1"); st.ConsecutiveFail != 4 || r.sp.Pending() != 1 {
		t.Fatalf("state = %+v with %d waiting, want the newer result stored and the refused one waiting", st, r.sp.Pending())
	}
	want := r.state("m1")
	r.sched.Store = faultStore{r.st, r.f}
	r.sched.Replay(bg)
	r.wantCount("m1", 5)
	if st := r.state("m1"); st != want {
		t.Fatalf("state = %+v after the old result, want it as before: %+v", st, want)
	}
}

// TestMonitorWithOnlyRefusedResultsKeepsUp refuses every result of a monitor.
// The spool must not grow without an end.
func TestMonitorWithOnlyRefusedResultsKeepsUp(t *testing.T) {
	r := newRig(t, "bad", "ok")
	r.f.set(refuse("bad", errRefused))
	most := 0
	for range 120 { // 40 minutes, with a check each 20 seconds
		r.kept("bad", fail)
		r.stored("ok", good)
		r.sched.Replay(bg)
		most = max(most, r.sp.Pending())
	}
	if n := r.sp.Checkpoint().Rejected; most > 40 || n < 100 {
		t.Fatalf("up to %d results waited, and %d were set aside; want no more than 40 and nearly all", most, n)
	}
}

// TestDamagedRecordIsSetAside damages a waiting record on disk. It cannot be
// read again, and must not hold the others for ever.
func TestDamagedRecordIsSetAside(t *testing.T) {
	r := newRig(t, "m1", "ok")
	r.stored("m1", good)
	r.f.set(every(errDown))
	r.kept("m1", fail)
	r.f.set(nil)
	f, err := os.OpenFile(filepath.Join(r.dir, "observations.log"), os.O_WRONLY, 0)
	r.must(err)
	if _, err := f.WriteAt([]byte("damage"), r.sp.Size()-20); err != nil {
		t.Fatal(err)
	}
	r.must(f.Close())
	id := r.sp.Waiting()[0].ID
	for range 70 {
		_, _ = r.check("ok", good)
		r.sched.Replay(bg)
	}
	b, err := os.ReadFile(filepath.Join(r.dir, "rejected.jsonl"))
	if err != nil || r.sp.Pending() != 0 || !strings.Contains(string(b), string(id)) || !strings.Contains(string(b), "torn frame") {
		t.Fatalf("%d waiting, rejected.jsonl: %s %v", r.sp.Pending(), b, err)
	}
}

// refusing refuses one record, as a database does that cannot hold it.
type refusing struct {
	store.Store
	id domain.ObservationID
}

func (s refusing) InTx(ctx context.Context, fn func(store.Store) error) error {
	return s.Store.InTx(ctx, func(tx store.Store) error { return fn(refusing{tx, s.id}) })
}

func (s refusing) ApplyObservation(ctx context.Context, obs domain.Observation) (bool, error) {
	if obs.ID == s.id {
		return false, errRefused
	}
	return s.Store.ApplyObservation(ctx, obs)
}

// TestDatabaseFaultNeverSetsAResultAside keeps the database broken for 8 hours,
// in the ways that could look like a bad record.
func TestDatabaseFaultNeverSetsAResultAside(t *testing.T) {
	cases := map[string]struct {
		bad  func(string, domain.MonitorID) error
		live bool // the results of the other monitor are stored
	}{
		"down for all":                           {every(errDown), false},
		"unknown error for all":                  {every(errors.New("something is wrong")), false},
		"unknown error for every write":          {on("ApplyObservation", errors.New("something is wrong")), false},
		"one monitor is locked, others go on":    {refuse("bad", context.DeadlineExceeded), true},
		"disk full for one, room for the others": {refuse("bad", fmt.Errorf("write: %w", syscall.ENOSPC)), true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "bad", "ok")
			r.stored("bad", good)
			r.stored("ok", good)
			r.f.set(c.bad)
			r.kept("bad", fail)
			for range 8 {
				for range 6 {
					_, _ = r.check("ok", good)
					r.sched.Replay(bg)
					if stored := !r.sp.Holds("ok"); stored != c.live {
						t.Fatalf("the result of the other monitor is stored: %v, want %v", stored, c.live)
					}
				}
				r.clk.Advance(time.Hour)
			}
			if n := r.sp.Checkpoint().Rejected; n != 0 {
				t.Fatalf("%d results set aside by a database fault", n)
			}
			r.f.set(nil)
			r.sched.Replay(bg)
			r.wantCount("bad", 2)
			r.wantCount("ok", 49)
		})
	}
}

// TestFaultsOfAFewMonitorsDoNotHoldTheOthers locks the rows of some monitors
// for ever. Their results are the oldest, and the others must still get through.
func TestFaultsOfAFewMonitorsDoNotHoldTheOthers(t *testing.T) {
	locked := []domain.MonitorID{"l1", "l2", "l3", "l4"}
	r := newRig(t, append(locked, "ok")...)
	r.stored("ok", good)
	r.f.set(every(errDown))
	r.kept("ok", good)
	for range 20 { // an outage that is over must not count against this monitor
		r.sched.Replay(bg)
	}
	r.f.set(nil)
	r.sched.Replay(bg)
	r.f.set(func(method string, m domain.MonitorID) error {
		if method == "ApplyObservation" && slices.Contains(locked, m) {
			return context.DeadlineExceeded
		}
		return nil
	})
	for _, id := range locked {
		r.kept(id, fail)
	}
	for i := range 10 {
		_, _ = r.check("ok", good)
		r.sched.Replay(bg)
		r.sched.Replay(bg)
		if r.sp.Holds("ok") {
			t.Fatalf("result %d of the other monitor still waits", i)
		}
	}
	r.f.set(nil)
	r.sched.Replay(bg)
	r.wantCount("ok", 12)
	for _, id := range locked {
		r.wantCount(id, 1)
	}
}

// TestDownDatabaseIsTriedAFewTimesOnly has results of many monitors. Each try
// can take 15 seconds when the database hangs.
func TestDownDatabaseIsTriedAFewTimesOnly(t *testing.T) {
	ids := []domain.MonitorID{"m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8"}
	r := newRig(t, ids...)
	for _, id := range ids {
		r.stored(id, good)
	}
	tries := 0
	r.f.set(func(method string, _ domain.MonitorID) error {
		if method == "begin" {
			tries++
		}
		return errDown
	})
	for _, id := range ids {
		r.kept(id, good)
	}
	tries = 0
	r.sched.Replay(bg)
	if tries != 3 {
		t.Fatalf("one look tried the database %d times, want 3", tries)
	}
}

// TestChecksDoNotWaitForADatabaseThatHangs runs a check while a replay hangs.
func TestChecksDoNotWaitForADatabaseThatHangs(t *testing.T) {
	r := newRig(t, "m1", "m2")
	r.stored("m1", good)
	r.stored("m2", good)
	r.f.set(every(errDown))
	r.kept("m1", fail)
	hangs, release := make(chan struct{}, 1), make(chan struct{})
	r.f.set(func(method string, _ domain.MonitorID) error {
		if method == "begin" {
			hangs <- struct{}{}
			<-release
		}
		return errDown
	})
	replayed, checked := make(chan struct{}), make(chan error, 1)
	go func() { r.sched.Replay(bg); close(replayed) }()
	<-hangs
	go func() { _, err := r.check("m2", fail); checked <- err }()
	select {
	case err := <-checked:
		if err == nil || r.sp.Pending() != 2 {
			t.Errorf("err=%v with %d waiting, want the result in the spool", err, r.sp.Pending())
		}
	case <-time.After(10 * time.Second):
		t.Error("the check waits for the database")
	}
	close(release)
	<-replayed
}

// TestMaintenanceCountsAtTheTimeOfTheCheck replays the results of a maintenance
// window after its end, and older ones in a window that began after them.
func TestMaintenanceCountsAtTheTimeOfTheCheck(t *testing.T) {
	r := newRig(t, "during", "before")
	r.stored("during", good)
	r.stored("before", good)
	until := r.clk.Now().Add(35 * time.Second)
	r.must(r.st.SetMaintenance(bg, "during", &until))
	r.f.set(every(errDown))
	r.kept("during", fail, fail, fail)
	down := r.kept("before", fail, fail, fail)[2]
	r.clk.Advance(time.Second)
	until = r.clk.Now().Add(time.Hour)
	r.must(r.st.SetMaintenance(bg, "before", &until))
	r.f.set(nil)
	r.sched.Replay(bg)
	if st := r.state("during"); st.State != domain.StateDown || len(r.incidents("during")) != 0 {
		t.Fatalf("state %+v, incidents %+v; want down with no incident", st, r.incidents("during"))
	}
	r.wantNotices(note("open", "before", down))
	at := r.stored("during", fail)[0] // the window is over
	r.wantNotices(note("open", "before", down), note("open", "during", at))
}

// TestSpoolThatTakesNothing has a database that works. The results go straight
// to it, but never past an older one of the same monitor.
func TestSpoolThatTakesNothing(t *testing.T) {
	r := newRig(t, "m1", "behind")
	r.stored("m1", good)
	r.stored("behind", fail)
	r.f.set(refuse("behind", errRefused))
	r.kept("behind", fail)
	r.f.set(nil)
	r.must(r.sp.Close())
	at := r.stored("m1", fail, fail, fail)
	if st := r.state("m1"); st.State != domain.StateDown || st.ConsecutiveFail != 3 {
		t.Fatalf("state = %+v, want down after 3 failures", st)
	}
	r.wantNotices(note("open", "m1", at[2]))
	r.kept("behind", fail)
	if st := r.state("behind"); st.ConsecutiveFail != 1 {
		t.Fatalf("state = %+v, want the one result from before", st)
	}
}

// TestSpoolThatTakesNothingAfterAnOutage has one database fault while the spool
// is out of order. Nothing waits then, so only a new result can show that the
// database is back.
func TestSpoolThatTakesNothingAfterAnOutage(t *testing.T) {
	r := newRig(t, "m1")
	r.stored("m1", good)
	r.must(r.sp.Close())
	r.f.set(every(errDown))
	if _, err := r.check("m1", fail); err == nil || errors.Is(err, schedule.ErrWaits) {
		t.Fatalf("err = %v, want one that says that the result is lost", err)
	}
	r.f.set(nil)
	at := r.stored("m1", fail, fail, fail)
	r.wantNotices(note("open", "m1", at[2]))
	if r.sched.DatabaseDown() {
		t.Error("the database still counts as down")
	}
}

// TestDeletedMonitorLeavesNothing deletes a monitor whose results wait.
func TestDeletedMonitorLeavesNothing(t *testing.T) {
	r := newRig(t, "m1", "m2")
	r.stored("m1", good)
	r.stored("m2", good)
	r.f.set(every(errDown))
	r.kept("m1", fail, fail, fail)
	r.kept("m2", good)
	r.f.set(nil)
	r.must(r.st.DeleteMonitor(bg, "m1"))
	r.sched.Replay(bg)
	r.wantCount("m1", 0)
	r.wantCount("m2", 2)
	if st := r.state("m1"); st.State != domain.StateUnknown || len(r.incidents("m1")) != 0 || r.sp.Checkpoint().Rejected != 0 {
		t.Fatalf("left behind: state %+v, incidents %v, checkpoint %+v", st, r.incidents("m1"), r.sp.Checkpoint())
	}
	r.wantNotices()
}

// TestMonitorDeletedDuringItsCheck is the same for a new result.
func TestMonitorDeletedDuringItsCheck(t *testing.T) {
	r := newRig(t, "m1")
	r.f.set(func(method string, _ domain.MonitorID) error {
		if method == "begin" { // the check is done, and its result comes too late
			return r.st.DeleteMonitor(bg, "m1")
		}
		return nil
	})
	if _, err := r.check("m1", fail); !errors.Is(err, store.ErrNoMonitor) {
		t.Fatalf("err = %v, want ErrNoMonitor", err)
	}
	r.wantCount("m1", 0)
	if st := r.state("m1"); st.State != domain.StateUnknown {
		t.Fatalf("alert state of a deleted monitor: %+v", st)
	}
}

// TestTextThatPostgreSQLRefusesIsCleaned uses what a target can send: a banner with a NUL.
func TestTextThatPostgreSQLRefusesIsCleaned(t *testing.T) {
	r := newRig(t, "m1")
	r.probe.message = "banner\x00 \xff end"
	r.stored("m1", fail)
	obs, err := r.st.ListObservations(bg, "m1", 1)
	r.must(err)
	if want := "banner \uFFFD end"; len(obs) != 1 || obs[0].Message != want {
		t.Fatalf("message = %q, want %q", obs[0].Message, want)
	}

	// A long one does not fill the spool. 0.1.0 put it there as it came.
	before := r.sp.Size()
	r.probe.message = strings.Repeat("x", 1<<20)
	r.stored("m1", fail)
	if n := r.sp.Size() - before; n > 2000 {
		t.Errorf("the result takes %d bytes in the spool", n)
	}
	r.must(r.sp.Accept(bg, domain.Observation{ID: "old", MonitorID: "m1", Outcome: fail, Sent: 1, FinishedAt: r.clk.Now(), Message: "a\x00" + r.probe.message}))
	r.sched.Replay(bg)
	all, err := r.st.ListObservations(bg, "m1", 10)
	r.must(err)
	for _, o := range all {
		if len(o.Message) > 600 || strings.Contains(o.Message, "\x00") {
			t.Errorf("result %s has a message of %d bytes", o.ID, len(o.Message))
		}
	}
	if len(all) != 3 {
		t.Errorf("%d results, want 3", len(all))
	}
}

// TestManyMonitorsThroughAFlappingDatabase runs checks and replays at the same
// time while calls fail. In the end each result counts once, and in order.
func TestManyMonitorsThroughAFlappingDatabase(t *testing.T) {
	ids := []domain.MonitorID{"m1", "m2", "m3", "m4", "m5", "m6"}
	r := newRig(t, ids...)
	r.probe.outcome = fail
	var calls int
	r.f.set(func(string, domain.MonitorID) error { // the caller holds the lock of faults
		if calls++; calls%50 > 35 {
			return errDown
		}
		return nil
	})
	const checks = 40
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			for range checks {
				r.clk.Advance(time.Millisecond)
				_, _ = r.sched.RunOnce(bg, id)
			}
		})
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				r.sched.Replay(bg)
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-done
	r.f.set(nil)
	r.sched.Replay(bg)
	for _, id := range ids {
		ran, err := r.st.ListObservations(bg, id, 1000)
		r.must(err)
		n := len(ran) // a check that could not read its monitor never ran
		r.wantCount(id, n)
		st := r.state(id)
		if n < 3 || st.ConsecutiveFail != n || !st.LastAt.Equal(ran[0].FinishedAt) {
			t.Fatalf("%s: state %+v after %d failures", id, st, n)
		}
		if incs := r.incidents(id); len(incs) != 1 || !incs[0].OpenedAt.Equal(ran[n-3].FinishedAt) {
			t.Fatalf("%s: incidents %+v, want one at the third failure %v", id, incs, ran[n-3].FinishedAt)
		}
	}
	if got := r.notices(); len(got) != len(ids) {
		t.Fatalf("notices = %q, want one for each monitor", got)
	}
}

// TestHealthSaysThatTheDatabaseIsDown checks each sign of it: a write that
// fails, and a read that fails while no check is due.
func TestHealthSaysThatTheDatabaseIsDown(t *testing.T) {
	r := newRig(t, "m1")
	r.stored("m1", good)
	down := func(want bool) {
		t.Helper()
		if got := r.svc.Health(bg)["database_down"]; got != want {
			t.Fatalf("database_down = %v, want %v", got, want)
		}
	}
	down(false)
	r.f.set(on("begin", errDown))
	if _, err := r.check("m1", good); !errors.Is(err, schedule.ErrWaits) {
		t.Fatalf("err = %v, want ErrWaits: the result is safe in the spool", err)
	}
	down(true)
	r.f.set(nil)
	r.sched.Replay(bg)
	down(false)
}
