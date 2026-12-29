package schedule

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

const (
	// writeTimeout limits the writes of one result. A database that hangs must
	// not hold a worker for longer.
	writeTimeout = 15 * time.Second
	// replayEvery is the time between two looks at the results that wait.
	replayEvery = 10 * time.Second
	// A result that the database refuses is set aside when results of its
	// monitor were refused for refusedFor, and it was refused refusedProofs
	// times, each time after another result was stored. The time lets a passing
	// fault end.
	refusedFor    = 10 * time.Minute
	refusedProofs = 5
	// maxFailures ends a replay: this many monitors in a row met a database
	// that does not work. One is not enough, as a lock can hold one monitor only.
	maxFailures = 3
)

// ErrWaits means that the result is safe in the spool, and not yet in the store.
var ErrWaits = errors.New("the result waits in the spool: the database has not taken it yet")

// errNotTried means that a result must wait before it goes to the store.
var errNotTried = errors.New("the database is down, or older results of the monitor wait")

// persist puts a new result in the spool, and then records it. It returns an
// error when the result is not in the store. Then it waits in the spool for
// Replay, if the spool took it. When the spool takes nothing, the store still can.
func (s *Scheduler) persist(ctx context.Context, obs domain.Observation) error {
	if obs.ID == "" {
		obs.ID = domain.ObservationID(domain.NewID())
	}
	obs.Message = domain.CleanMessage(obs.Message)
	s.mu.Lock()
	s.running[obs.MonitorID] = obs.ID // Replay leaves it to this worker
	s.mu.Unlock()

	// The spool comes first, and waits for nothing: a crash loses a result that
	// is only in memory.
	down := s.storeDown()
	spoolErr := s.Spool.Accept(ctx, obs)
	if spoolErr != nil {
		s.Log.Error("the spool takes no result", "err", spoolErr)
		down = nil // the store is the only chance left: try it
	}
	storeErr := s.recordNew(ctx, obs, down)
	switch {
	case storeErr == nil, errors.Is(storeErr, store.ErrNoMonitor):
		return storeErr
	case spoolErr != nil:
		return fmt.Errorf("the result is lost: %w", errors.Join(spoolErr, storeErr))
	}
	return ErrWaits // the log has the reason
}

// recordNew records a new result when its turn comes. A worker does not wait for
// a database that is down: it gives up when down is closed.
func (s *Scheduler) recordNew(ctx context.Context, obs domain.Observation, down <-chan struct{}) error {
	if isClosed(down) {
		return errNotTried
	}
	waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	select {
	case s.recording <- struct{}{}:
		defer func() { <-s.recording }()
	case <-down:
		return errNotTried
	case <-waitCtx.Done():
		return errNotTried
	}
	// A result never passes an older one of its monitor. No newer one can be
	// there, as a monitor runs one check at a time.
	if isClosed(down) || s.Spool.OthersWait(obs.ID, obs.MonitorID) {
		return errNotTried
	}
	return s.record(ctx, obs, false)
}

// storeDown returns a channel that is closed while the database takes no results.
func (s *Scheduler) storeDown() <-chan struct{} {
	s.downMu.Lock()
	defer s.downMu.Unlock()
	return s.down
}

// setStoreDown reports whether that is news.
func (s *Scheduler) setStoreDown(down bool) bool {
	s.downMu.Lock()
	defer s.downMu.Unlock()
	if isClosed(s.down) == down {
		return false
	}
	if down {
		close(s.down)
	} else {
		s.down = make(chan struct{})
	}
	return true
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// record moves one result from the spool to the store: the one step for a new
// result and for one that waited. The caller holds the token of recording.
//
// All that a result changes is one transaction, and only a result that is new
// in the store changes anything. So it counts once, also when a crash comes
// before Commit and the spool gives it again. A shutdown does not stop it.
func (s *Scheduler) record(ctx context.Context, obs domain.Observation, waited bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	isNew := false
	m, err := s.Store.GetMonitor(ctx, obs.MonitorID)
	if store.IsNotFound(err) {
		err = store.ErrNoMonitor
	}
	if err == nil {
		err = s.Store.InTx(ctx, func(tx store.Store) (err error) {
			isNew, err = tx.ApplyObservation(ctx, obs)
			if err != nil || !isNew || obs.CollectorSelf {
				return err
			}
			return s.advanceState(ctx, tx, m, obs, waited)
		})
	}
	gone := errors.Is(err, store.ErrNoMonitor)
	if err != nil && !gone {
		if store.Unavailable(err) && s.setStoreDown(true) {
			s.Log.Error("the database takes no results; they wait in the spool", "err", err)
		}
		return err
	}
	if s.setStoreDown(false) {
		s.Log.Info("the database takes results again")
	}
	if gone {
		s.Log.Info("result dropped: its monitor was deleted", "monitor", obs.MonitorID)
	}
	if isNew {
		s.stored.Add(1)
	}
	s.Spool.Commit(obs.ID)
	return err
}

// advanceState applies obs to the alert state, and to the incident.
func (s *Scheduler) advanceState(ctx context.Context, tx store.Store, m domain.Monitor, obs domain.Observation, waited bool) error {
	prev, err := tx.GetAlertState(ctx, m.ID)
	if err != nil {
		return err
	}
	// A newer result can pass one that the database refused for a long time.
	// The old one must not turn the state back.
	if waited && obs.FinishedAt.Before(prev.LastAt) {
		return nil
	}
	next := domain.ApplyObservation(prev, obs, m.FailThreshold, m.RecoverThreshold)
	if err := tx.PutAlertState(ctx, next); err != nil {
		return err
	}
	stillBad := next.State.Bad() && obs.Outcome != domain.OutcomeOK
	if s.OnStateChange == nil || (prev.State == next.State && !stillBad) {
		return nil
	}
	return s.OnStateChange(ctx, tx, m, domain.StateChange{
		Prev: prev.State, Next: next.State, Message: obs.Message, At: obs.FinishedAt, More: !s.Spool.Newest(obs.ID),
	})
}

// refusal is what is known about a result that the database refuses.
type refusal struct {
	stored int64 // Scheduler.stored at the last refusal
	proofs int   // refusals that came after another result was stored
}

// refusedMonitor is a monitor with refused results, for as long as any of its
// results wait.
type refusedMonitor struct {
	since time.Time
	// proven means that the database took other results between two refusals.
	// Then each result behind the first is tried too, so that a monitor whose
	// every result is refused does not fill the spool.
	proven bool
}

// replayLoop runs Replay now and then every replayEvery.
func (s *Scheduler) replayLoop(ctx context.Context) {
	t := time.NewTicker(replayEvery)
	defer t.Stop()
	for {
		s.Replay(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Replay records the results that wait in the spool: those of an outage, and
// those of a run that ended before it stored them. The oldest goes first, so
// each monitor's results come in order. Only one Replay may run at a time.
func (s *Scheduler) Replay(ctx context.Context) {
	total := 0
	for {
		n := s.replayPass(ctx)
		if total += n; n == 0 {
			break // else look again: new results came in behind the old ones
		}
	}
	if total > 0 {
		s.Log.Info("replayed results from the spool", "count", total)
	}
}

// replayPass tries each waiting result once, and returns how many left the
// spool. The monitors with the fewest faults go first, each oldest first.
func (s *Scheduler) replayPass(ctx context.Context) int {
	done, failures := 0, 0
	held := map[domain.MonitorID]bool{}    // an older result of the monitor must go first
	refused := map[domain.MonitorID]bool{} // in this pass
	waiting := s.Spool.Waiting()
	// A new result that its worker is about to record does not need a replay.
	s.mu.Lock()
	waiting = slices.DeleteFunc(waiting, func(w spool.Waiting) bool { return s.running[w.Monitor] == w.ID })
	s.mu.Unlock()
	// Else a few monitors that always meet a fault, such as a locked row, end
	// each pass before the others get a turn.
	slices.SortStableFunc(waiting, func(a, b spool.Waiting) int { return cmp.Compare(s.faults[a.Monitor], s.faults[b.Monitor]) })
	for _, w := range waiting {
		if held[w.Monitor] {
			continue
		}
		if ctx.Err() != nil || failures == maxFailures {
			break
		}
		obs, err := s.replayOne(ctx, w.ID, w.Monitor)
		switch {
		case errors.Is(err, errGone):
		case err == nil || errors.Is(err, store.ErrNoMonitor):
			delete(s.refusals, w.ID)
			delete(s.faults, w.Monitor)
			done++
			failures = 0
		case store.Unavailable(err):
			held[w.Monitor] = true
			failures++
			s.faults[w.Monitor]++
		default:
			delete(s.faults, w.Monitor)
			held[w.Monitor] = !s.refused(obs, err, !refused[w.Monitor])
			refused[w.Monitor] = true
		}
	}
	maps.DeleteFunc(s.refusedMonitors, func(id domain.MonitorID, _ *refusedMonitor) bool { return !s.Spool.Holds(id) })
	return done
}

// errGone means that a new result was still on its way when the pass listed it.
var errGone = errors.New("stored by now")

func (s *Scheduler) replayOne(ctx context.Context, id domain.ObservationID, m domain.MonitorID) (domain.Observation, error) {
	s.recording <- struct{}{}
	defer func() { <-s.recording }()
	obs, ok, err := s.Spool.Read(id)
	if err != nil {
		s.Log.Error("spool read", "err", err)
		return domain.Observation{ID: id, MonitorID: m}, err // all that is left of a damaged record
	}
	if !ok {
		return obs, errGone
	}
	obs.Message = domain.CleanMessage(obs.Message) // 0.1.0 put it in its spool as it came
	return obs, s.record(ctx, obs, true)
}

// refused judges a result that the database refused just now, with an error
// that does not name a fault of the database. It sets the result aside when
// the proof is there. It reports whether the newer results of the monitor may
// go on. first means that no older result of the monitor was refused in this pass.
func (s *Scheduler) refused(obs domain.Observation, reason error, first bool) bool {
	now, stored := s.Clock.Now(), s.stored.Load()
	r, seen := s.refusals[obs.ID]
	if seen && stored > r.stored {
		r.proofs++
	}
	r.stored = stored
	s.refusals[obs.ID] = r

	m := s.refusedMonitors[obs.MonitorID]
	if m == nil {
		m = &refusedMonitor{since: now}
		s.refusedMonitors[obs.MonitorID] = m
		s.Log.Warn("the database refuses a result; it waits in the spool", "err", reason, "id", obs.ID, "monitor", obs.MonitorID)
	}
	m.proven = m.proven || r.proofs > 0
	if now.Sub(m.since) < refusedFor {
		return false
	}
	if r.proofs < refusedProofs {
		// When no other monitor gives a proof, the next result of this one can:
		// one try, not all of them, as the fault may be the database after all.
		return m.proven || first
	}
	if err := s.Spool.SetAside(obs, reason, now); err != nil {
		s.Log.Error("result not set aside", "err", err, "id", obs.ID)
		return false
	}
	delete(s.refusals, obs.ID)
	s.Log.Error("result set aside in rejected.jsonl: the database refuses it", "err", reason, "id", obs.ID, "monitor", obs.MonitorID)
	return true
}
