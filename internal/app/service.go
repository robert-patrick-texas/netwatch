package app

import (
	"context"
	"fmt"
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
	// OnStateChange is invoked after alert state updates (incidents/notify). Optional.
	OnStateChange func(ctx context.Context, m domain.Monitor, prev, next domain.CheckState, msg string)
	// Clock drives incidents and the notification outbox. Nil means the real clock.
	Clock clock.Clock
}

func (s *Service) now() time.Time {
	if s.Clock != nil {
		return s.Clock.Now().UTC()
	}
	return time.Now().UTC()
}

// AddMonitorRequest creates host+endpoint+monitor in one shot.
type AddMonitorRequest struct {
	Name     string            `json:"name"`
	Type     domain.CheckType  `json:"type"`
	Target   string            `json:"target"`
	GroupID  domain.GroupID    `json:"group_id,omitempty"`
	Interval time.Duration     `json:"interval,omitempty"`
	Params   map[string]string `json:"params,omitempty"`
	IPFamily domain.IPFamily   `json:"ip_family,omitempty"`
	HostName string            `json:"host_name,omitempty"`
	SpreadN  int               `json:"spread_n,omitempty"`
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
}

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
	switch st := s.Store.(type) {
	case *store.SQLite:
		return st.EnsureRootGroup(ctx)
	case *store.Postgres:
		return st.EnsureRootGroup(ctx)
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return "", err
	}
	for _, g := range groups {
		if g.Name == "root" {
			return g.ID, nil
		}
	}
	return "", fmt.Errorf("no root group")
}

// checkAddMonitor checks the fields AddMonitor needs, before anything is stored.
func checkAddMonitor(req AddMonitorRequest) error {
	if req.Name == "" || req.Target == "" || req.Type == "" {
		return fmt.Errorf("name, type, and target are required")
	}
	switch req.Type {
	case domain.CheckHTTP, domain.CheckICMP, domain.CheckTCP, domain.CheckTLS, domain.CheckDNS, domain.CheckSSH:
	default:
		return fmt.Errorf("unsupported check type %q", req.Type)
	}
	if !domain.ValidInterval(req.Interval) && req.Interval != 0 {
		return fmt.Errorf("invalid interval %s", req.Interval)
	}
	return nil
}

func (s *Service) AddMonitor(ctx context.Context, req AddMonitorRequest) (domain.Monitor, error) {
	if err := checkAddMonitor(req); err != nil {
		return domain.Monitor{}, err
	}
	gid := req.GroupID
	if gid == "" {
		var err error
		gid, err = s.EnsureRoot(ctx)
		if err != nil {
			return domain.Monitor{}, err
		}
	}
	now := time.Now().UTC()
	hostName := req.HostName
	if hostName == "" {
		hostName = req.Name
	}
	h := domain.Host{ID: domain.HostID(domain.NewID()), Name: hostName, CreatedAt: now, UpdatedAt: now}
	if err := s.Store.UpsertHost(ctx, h); err != nil {
		return domain.Monitor{}, err
	}
	fam := req.IPFamily
	if fam == "" {
		fam = domain.IPAny
	}
	ep := domain.Endpoint{
		ID: domain.EndpointID(domain.NewID()), HostID: h.ID, Name: req.Name,
		Target: req.Target, IPFamily: fam, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.UpsertEndpoint(ctx, ep); err != nil {
		return domain.Monitor{}, err
	}
	spread := req.SpreadN
	if spread <= 0 {
		spread = 1
	}
	m := domain.Monitor{
		ID: domain.MonitorID(domain.NewID()), EndpointID: ep.ID, PrimaryGroup: gid,
		Name: req.Name, Type: req.Type, Params: req.Params,
		IntervalNs: int64(req.Interval), SpreadN: spread,
		FailThreshold: domain.DefaultFailThreshold, RecoverThreshold: domain.DefaultRecoverThreshold,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.UpsertMonitor(ctx, m); err != nil {
		return domain.Monitor{}, err
	}
	return m, nil
}

func (s *Service) ListStatus(ctx context.Context) ([]StatusRow, error) {
	monitors, err := s.Store.ListMonitors(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	tree, err := policy.NewTree(groups)
	if err != nil {
		return nil, err
	}
	eps, err := s.Store.ListEndpoints(ctx)
	if err != nil {
		return nil, err
	}
	epByID := map[domain.EndpointID]domain.Endpoint{}
	for _, e := range eps {
		epByID[e.ID] = e
	}
	spoolDeg := s.Spool != nil && (s.Spool.Degraded() || s.Spool.GapExposed())
	now := time.Now().UTC()
	var rows []StatusRow
	for _, m := range monitors {
		st, _ := s.Store.GetAlertState(ctx, m.ID)
		ev := tree.ResolveInterval(m)
		ep := epByID[m.EndpointID]
		staleAfter := ev.Interval * time.Duration(domain.DefaultStaleMult)
		if !m.Paused {
			st = domain.MarkStale(st, now, staleAfter)
		}
		row := StatusRow{
			MonitorID: m.ID, Name: m.Name, Type: m.Type, Target: ep.Target,
			State: st.State, LastOutcome: st.LastOutcome, LastAt: st.LastAt,
			Interval: ev.Interval, IntervalSource: ev.Source,
			Paused: m.Paused, SpreadN: m.SpreadN, CollectorDegraded: spoolDeg,
		}
		if m.MaintenanceUntil != nil && m.MaintenanceUntil.After(now) {
			row.Maintenance = true
		}
		if obs, err := s.Store.ListObservations(ctx, m.ID, 1); err == nil && len(obs) > 0 {
			row.Message = obs[0].Message
			if obs[0].CollectorSelf {
				row.CollectorDegraded = true
			}
			if len(obs[0].RTTsNs) > 0 {
				row.LastRTTNs = obs[0].RTTsNs[0]
			}
			row.JitterNs = obs[0].JitterNs
			if st.LastAt.IsZero() {
				row.LastOutcome = obs[0].Outcome
				row.LastAt = obs[0].FinishedAt
			}
		}
		if st.State == "" {
			row.State = domain.StateUnknown
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Availability computes a time-weighted SLA report for a monitor over [from, to).
func (s *Service) Availability(ctx context.Context, id domain.MonitorID, from, to time.Time) (domain.AvailabilityReport, error) {
	m, err := s.Store.GetMonitor(ctx, id)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	obs, err := s.Store.ListObservations(ctx, id, 10_000)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	// ListObservations is newest-first; reverse for chronological walk.
	for i, j := 0, len(obs)-1; i < j; i, j = i+1, j-1 {
		obs[i], obs[j] = obs[j], obs[i]
	}
	var filtered []domain.Observation
	for _, o := range obs {
		if o.FinishedAt.Before(from) || !o.FinishedAt.Before(to) {
			continue
		}
		if o.CollectorSelf {
			continue
		}
		filtered = append(filtered, o)
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	tree, err := policy.NewTree(groups)
	if err != nil {
		return domain.AvailabilityReport{}, err
	}
	ev := tree.ResolveInterval(m)
	staleAfter := ev.Interval * time.Duration(domain.DefaultStaleMult)
	var maint, paused []avail.TimeRange
	if m.MaintenanceUntil != nil {
		// Approximate: treat current maint window as ending at MaintenanceUntil
		// starting at from if still active (full history of maint intervals is M3).
		start := from
		if m.UpdatedAt.After(from) {
			start = m.UpdatedAt
		}
		if m.MaintenanceUntil.After(from) {
			end := *m.MaintenanceUntil
			if end.After(to) {
				end = to
			}
			if end.After(start) {
				maint = append(maint, avail.TimeRange{Start: start, End: end})
			}
		}
	}
	if m.Paused {
		paused = append(paused, avail.TimeRange{Start: from, End: to})
	}
	failTh, recoverTh := m.FailThreshold, m.RecoverThreshold
	return avail.FromObservations(from, to, filtered, failTh, recoverTh, staleAfter, maint, paused), nil
}

// Buckets returns latency rollups with percentiles for a monitor.
func (s *Service) Buckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]BucketView, error) {
	rs, ok := s.Store.(interface {
		ListBuckets(context.Context, domain.MonitorID, domain.BucketKind, time.Time, time.Time) ([]domain.LatencyBucket, error)
	})
	if !ok {
		return nil, fmt.Errorf("store does not support rollups")
	}
	if kind == "" {
		kind = domain.Bucket1m
	}
	buckets, err := rs.ListBuckets(ctx, id, kind, from, to)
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

// RunRetention purges old raw/rollup data and compacts recent 1m → 15m buckets.
func (s *Service) RunRetention(ctx context.Context) error {
	now := time.Now().UTC()
	type purger interface {
		PurgeRetention(context.Context, time.Time) error
		Compact15m(context.Context, domain.MonitorID, time.Time) error
		ListBuckets(context.Context, domain.MonitorID, domain.BucketKind, time.Time, time.Time) ([]domain.LatencyBucket, error)
	}
	p, ok := s.Store.(purger)
	if !ok {
		return nil
	}
	if err := p.PurgeRetention(ctx, now); err != nil {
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
		ones, err := p.ListBuckets(ctx, m.ID, domain.Bucket1m, from, curStart)
		if err != nil {
			continue
		}
		fifteens, err := p.ListBuckets(ctx, m.ID, domain.Bucket15m, from, curStart)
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
			_ = p.Compact15m(ctx, m.ID, start)
		}
	}
	if s.Spool != nil {
		_ = s.Spool.Reclaim(ctx)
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
	until := time.Now().UTC().Add(d)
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

func (s *Service) CreateGroup(ctx context.Context, name string, parent domain.GroupID, interval time.Duration) (domain.Group, error) {
	if name == "" {
		return domain.Group{}, fmt.Errorf("name is required")
	}
	if interval != 0 && !domain.ValidInterval(interval) {
		return domain.Group{}, fmt.Errorf("invalid interval %s", interval)
	}
	groups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return domain.Group{}, err
	}
	if parent != "" {
		found := false
		for _, g := range groups {
			if g.ID == parent {
				found = true
				break
			}
		}
		if !found {
			return domain.Group{}, fmt.Errorf("parent group %s not found", parent)
		}
	}
	g := domain.Group{ID: domain.GroupID(domain.NewID()), Name: name, IntervalNs: int64(interval)}
	if parent != "" {
		g.ParentID = &parent
	}
	// Reject cycles / duplicates via tree build of prospective set.
	trial := append(groups, g)
	if _, err := policy.NewTree(trial); err != nil {
		return domain.Group{}, err
	}
	if err := s.Store.UpsertGroup(ctx, g); err != nil {
		return domain.Group{}, err
	}
	return g, nil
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
		cp := s.Spool.Checkpoint()
		out["spool_checkpoint_seq"] = cp.Seq
	}
	if s.Scheduler != nil {
		out["active_workers"] = s.Scheduler.Metrics.ActiveWorkers.Load()
		out["missed_work"] = s.Scheduler.Metrics.MissedWork.Load()
		out["probe_starts"] = s.Scheduler.Metrics.ProbeStarts.Load()
	}
	return out
}
