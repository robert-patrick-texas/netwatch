package app

import (
	"context"
	"fmt"
	"slices"
	"sync"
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
	LastRTTNs         int64             `json:"last_rtt_ns,omitempty"`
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
			MonitorID: m.ID, Name: m.Name, Type: m.Type, Target: targets[m.EndpointID],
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
		if len(last.RTTsNs) > 0 {
			row.LastRTTNs = last.RTTsNs[0]
		}
		// A check that could not run leaves no state, only its result.
		if n := len(last.Recent); n > 0 && st.LastAt.IsZero() {
			row.LastOutcome, row.LastAt = last.Recent[n-1], last.FinishedAt
		}
		rows = append(rows, row)
	}
	return rows, nil
}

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

// RunRetention makes room in the spool, purges old raw/rollup data and compacts
// recent 1m → 15m buckets.
func (s *Service) RunRetention(ctx context.Context) error {
	if s.Spool != nil {
		_ = s.Spool.Reclaim(ctx) // first: it must not wait for a database that fails
	}
	now := s.now()
	if err := s.Store.PurgeRetention(ctx, now); err != nil {
		return err
	}
	mons, err := s.Store.ListMonitors(ctx)
	if err != nil {
		return err
	}
	// Compact completed 15m windows that have 1m children and no 15m bucket yet.
	// Grace: only compact windows that ended ≥2m ago so late writes can land in 1m first.
	curStart, _ := rollup.Align15m(now)
	graceCutoff := now.Add(-2 * time.Minute)
	from := now.Add(-domain.Bucket1mRetain)
	for _, m := range mons {
		ones, err := s.Store.ListBuckets(ctx, m.ID, domain.Bucket1m, from, curStart)
		if err != nil {
			continue
		}
		fifteens, err := s.Store.ListBuckets(ctx, m.ID, domain.Bucket15m, from, curStart)
		if err != nil {
			continue
		}
		have15 := map[int64]struct{}{}
		for _, b := range fifteens {
			have15[b.Start.Unix()] = struct{}{}
		}
		seen := map[int64]struct{}{}
		for _, b := range ones {
			start, end := rollup.Align15m(b.Start)
			if !start.Before(curStart) {
				continue // leave the in-progress 15m window alone
			}
			if !end.Before(graceCutoff) {
				continue // grace period for late 1m writes
			}
			key := start.Unix()
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			if _, ok := have15[key]; ok {
				continue // already compacted
			}
			_ = s.Store.Compact15m(ctx, m.ID, start)
		}
	}
	return nil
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
