package app

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"netwatch/internal/avail"
	"netwatch/internal/buildinfo"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/policy"
	"netwatch/internal/rollup"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

// Service is the shared application API for CLI, TUI, and HTTP.
type Service struct {
	Store       store.Store
	Spool       *spool.Spool
	Scheduler   *schedule.Scheduler
	RequireAuth bool // force Bearer tokens even on loopback HTTP
	// Clock is the time for all that the service does. Nil means the real clock.
	Clock clock.Clock

	// mu lets one change of the monitors and groups run at a time: what an edit
	// read and checked must still hold when it writes.
	mu sync.Mutex

	recent recentRead
}

func (s *Service) now() time.Time {
	if s.Clock != nil {
		return s.Clock.Now().UTC()
	}
	return time.Now().UTC()
}

// StatusRow is a monitor status line for CLI/TUI/web.
type StatusRow struct {
	MonitorID         domain.MonitorID  `json:"monitor_id"`
	Name              string            `json:"name"`
	Type              domain.CheckType  `json:"type"`
	Target            string            `json:"target"`
	State             domain.CheckState `json:"state"`
	LastOutcome       domain.Outcome    `json:"last_outcome"`
	LastAt            time.Time         `json:"last_at"`
	Interval          time.Duration     `json:"interval"`
	IntervalSource    string            `json:"interval_source"`
	Paused            bool              `json:"paused"`
	Maintenance       bool              `json:"maintenance"`
	LastRTTNs         int64             `json:"last_rtt_ns,omitempty"` // the mean of the replies to the last check
	JitterNs          int64             `json:"jitter_ns,omitempty"`
	SpreadN           int               `json:"spread_n,omitempty"`
	Message           string            `json:"message,omitempty"`
	CollectorDegraded bool              `json:"collector_degraded"`
	GroupID           domain.GroupID    `json:"group_id"`
	Group             string            `json:"group"`
	Tags              []string          `json:"tags"`   // its own, and those of its groups
	Recent            []domain.Outcome  `json:"recent"` // of the last checks, oldest first
}

// recentChecks is how many outcomes a status row shows.
const recentChecks = 30

// BucketView is a latency rollup with computed percentiles.
type BucketView struct {
	domain.LatencyBucket
	Mean  float64 `json:"mean_rtt_ns"`
	Loss  float64 `json:"loss"`
	P50Ns int64   `json:"p50_ns"`
	P90Ns int64   `json:"p90_ns"`
	P95Ns int64   `json:"p95_ns"`
}

func (s *Service) EnsureRoot(ctx context.Context) (domain.GroupID, error) {
	return s.Store.EnsureRootGroup(ctx)
}

// ListStatus returns a row for each monitor. It runs the same few statements for
// any number of monitors: each open browser asks for the list every 2 seconds.
func (s *Service) ListStatus(ctx context.Context) ([]StatusRow, error) {
	monitors, err := s.Store.ListMonitors(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	tree, _ := policy.TolerantTree(groups)
	eps, err := s.Store.ListEndpoints(ctx)
	if err != nil {
		return nil, err
	}
	targets := make(map[domain.EndpointID]string, len(eps))
	for _, e := range eps {
		targets[e.ID] = e.Target
	}
	states, err := s.Store.ListAlertStates(ctx)
	if err != nil {
		return nil, err
	}
	stateOf := make(map[domain.MonitorID]domain.AlertState, len(states))
	for _, st := range states {
		stateOf[st.MonitorID] = st
	}
	results, err := s.Store.ListLatest(ctx, recentChecks)
	if err != nil {
		return nil, err
	}
	latest := make(map[domain.MonitorID]domain.Latest, len(results))
	for _, l := range results {
		latest[l.MonitorID] = l
	}
	spoolDeg := s.Spool != nil && (s.Spool.Degraded() || s.Spool.GapExposed())
	now := s.now()
	rows := make([]StatusRow, 0, len(monitors))
	for _, m := range monitors {
		st := stateOf[m.ID]
		ev := tree.ResolveInterval(m)
		if !m.Paused {
			st = domain.MarkStale(st, now, ev.Interval*time.Duration(domain.DefaultStaleMult))
		}
		if st.State == "" {
			st.State = domain.StateUnknown
		}
		last := latest[m.ID]
		row := StatusRow{
			MonitorID: m.ID, Name: m.Name, Type: m.Type, Target: domain.RedactTarget(targets[m.EndpointID]),
			State: st.State, LastOutcome: st.LastOutcome, LastAt: st.LastAt,
			Interval: ev.Interval, IntervalSource: ev.Source,
			Paused: m.Paused, Maintenance: m.MaintenanceUntil != nil && m.MaintenanceUntil.After(now),
			JitterNs: last.JitterNs, SpreadN: m.SpreadN, Message: last.Message,
			CollectorDegraded: spoolDeg || last.CollectorSelf,
			GroupID:           m.PrimaryGroup, Tags: tree.MergeTags(m), Recent: last.Recent,
		}
		if g := tree.Groups[m.PrimaryGroup]; g != nil {
			row.Group = g.Name
		}
		for _, rtt := range last.RTTsNs {
			row.LastRTTNs += rtt
		}
		row.LastRTTNs /= max(1, int64(len(last.RTTsNs)))
		// A check that could not run leaves no state, only its result.
		if len(last.Recent) > 0 && st.LastAt.IsZero() {
			row.LastOutcome, row.LastAt = last.Outcome, last.FinishedAt
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// recentAge is how old the rows of RecentStatus and a public page can be. The
// live stream sends its rows every 2 seconds.
const recentAge = time.Second

// recentRead is the last answer for the readers that can be many: the live streams,
// and the public pages, which anyone can load. All of them together cause one
// read of the database a second at most, or they would hold up the checks.
type recentRead struct {
	changes atomic.Int64 // counts the calls of StatusChanged

	mu   sync.Mutex // one read at a time
	seen int64      // changes, at the start of the read
	at   time.Time
	last snapshot
	err  error
}

// snapshot is never changed once it is made: its readers share it.
type snapshot struct {
	rows  []StatusRow
	byID  map[domain.MonitorID]StatusRow
	pages []domain.StatusPage
}

func (s *Service) readSnapshot(ctx context.Context) (snapshot, error) {
	pages, err := s.Store.ListStatusPages(ctx)
	if err != nil {
		return snapshot{}, err
	}
	rows, err := s.ListStatus(ctx)
	if err != nil {
		return snapshot{}, err
	}
	byID := make(map[domain.MonitorID]StatusRow, len(rows))
	for _, r := range rows {
		byID[r.MonitorID] = r
	}
	return snapshot{rows, byID, pages}, nil
}

func (s *Service) snapshot(ctx context.Context) (snapshot, error) {
	c := &s.recent
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.changes.Load(); c.at.IsZero() || c.seen != n || time.Since(c.at) >= recentAge {
		// The answer is for the others too, so it does not end with this reader.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		c.last, c.err = s.readSnapshot(ctx)
		c.seen, c.at = n, time.Now()
	}
	return c.last, c.err
}

// RecentStatus is ListStatus for the live streams. Nobody may change the rows.
func (s *Service) RecentStatus(ctx context.Context) ([]StatusRow, error) {
	last, err := s.snapshot(ctx)
	return last.rows, err
}

// StatusChanged makes the next reader read the database. Else a user could see
// the state from before a change just made.
func (s *Service) StatusChanged() { s.recent.changes.Add(1) }

// checksBefore is how many checks Availability first reads before a report's
// window, to find the state at its start.
const checksBefore = 100

// Availability computes a time-weighted SLA report for a monitor over [from, to).
func (s *Service) Availability(ctx context.Context, id domain.MonitorID, from, to time.Time) (domain.AvailabilityReport, error) {
	m, err := s.Store.GetMonitor(ctx, id)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	// A collector error says nothing about the target.
	collectorSelf := func(o domain.Observation) bool { return o.CollectorSelf }
	var obs []domain.Observation
	for n := checksBefore; ; n *= 10 {
		if obs, err = s.Store.ListObservationsBefore(ctx, id, from, n); err != nil {
			return domain.AvailabilityReport{}, err
		}
		all := len(obs) < n
		obs = slices.DeleteFunc(obs, collectorSelf)
		slices.Reverse(obs)
		if all || avail.SettlesState(obs, m.FailThreshold, m.RecoverThreshold) {
			break
		}
	}
	during, err := s.Store.ListObservationsBetween(ctx, id, from, to)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	obs = append(obs, slices.DeleteFunc(during, collectorSelf)...)
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	tree, _ := policy.TolerantTree(groups)
	ev := tree.ResolveInterval(m)
	staleAfter := ev.Interval * time.Duration(domain.DefaultStaleMult)
	excl, err := s.Store.ListExclusions(ctx, id, from, to)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	return avail.FromObservations(from, to, s.now(), obs, m.FailThreshold, m.RecoverThreshold, staleAfter, excl), nil
}

// Buckets returns latency rollups with percentiles for a monitor.
func (s *Service) Buckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]BucketView, error) {
	if kind == "" {
		kind = domain.Bucket1m
	}
	buckets, err := s.Store.ListBuckets(ctx, id, kind, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]BucketView, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, BucketView{
			LatencyBucket: b,
			Mean:          rollup.Mean(b),
			Loss:          rollup.Loss(b),
			P50Ns:         rollup.Percentile(b.Hist, 0.50),
			P90Ns:         rollup.Percentile(b.Hist, 0.90),
			P95Ns:         rollup.Percentile(b.Hist, 0.95),
		})
	}
	return out, nil
}

// RunRetention makes room in the spool, and purges old rows from the store.
func (s *Service) RunRetention(ctx context.Context) error {
	if s.Spool != nil {
		_ = s.Spool.Reclaim(ctx) // first: it must not wait for a database that fails
	}
	return s.Store.PurgeRetention(ctx, s.now())
}

func (s *Service) Pause(ctx context.Context, id domain.MonitorID) error {
	return s.Store.SetPaused(ctx, id, true)
}

func (s *Service) Resume(ctx context.Context, id domain.MonitorID) error {
	return s.Store.SetPaused(ctx, id, false)
}

func (s *Service) SetMaintenance(ctx context.Context, id domain.MonitorID, d time.Duration) error {
	until := s.now().Add(d)
	return s.Store.SetMaintenance(ctx, id, &until)
}

func (s *Service) ClearMaintenance(ctx context.Context, id domain.MonitorID) error {
	return s.Store.SetMaintenance(ctx, id, nil)
}

func (s *Service) History(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Observation, error) {
	return s.Store.ListObservations(ctx, id, limit)
}

func (s *Service) CheckNow(ctx context.Context, id domain.MonitorID) (domain.Observation, error) {
	if s.Scheduler == nil {
		return domain.Observation{}, fmt.Errorf("scheduler not available")
	}
	return s.Scheduler.RunOnce(ctx, id)
}

func (s *Service) Health(ctx context.Context) map[string]any {
	out := map[string]any{
		"ok":             true,
		"version":        buildinfo.Version,
		"spool_degraded": s.Spool != nil && s.Spool.Degraded(),
		"spool_full":     s.Spool != nil && s.Spool.Full(),
		"spool_gap":      s.Spool != nil && s.Spool.GapExposed(),
	}
	if s.Spool != nil {
		out["spool_size"] = s.Spool.Size()
		out["spool_waiting"] = s.Spool.Pending()
		cp := s.Spool.Checkpoint()
		out["spool_checkpoint_seq"] = cp.Seq
		out["spool_rejected"] = cp.Rejected
		_, out["unclean_start"] = s.Spool.Unclean()
	}
	if s.Scheduler != nil {
		out["database_down"] = s.Scheduler.DatabaseDown()
		out["active_workers"] = s.Scheduler.Metrics.ActiveWorkers.Load()
		out["missed_work"] = s.Scheduler.Metrics.MissedWork.Load()
		out["schedule_lag_ns"] = s.Scheduler.Metrics.ScheduleLagNs.Load()
		out["probe_starts"] = s.Scheduler.Metrics.ProbeStarts.Load()
		out["group_problems"] = s.Scheduler.Metrics.GroupProblems.Load()
	}
	return out
}
