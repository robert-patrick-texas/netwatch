package app

import (
	"context"
	"fmt"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/policy"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

// Service is the shared application API for CLI, TUI, and HTTP.
type Service struct {
	Store     store.Store
	Spool     *spool.Spool
	Scheduler *schedule.Scheduler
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
	Message           string            `json:"message,omitempty"`
	CollectorDegraded bool              `json:"collector_degraded"`
}

func (s *Service) EnsureRoot(ctx context.Context) (domain.GroupID, error) {
	if sq, ok := s.Store.(*store.SQLite); ok {
		return sq.EnsureRootGroup(ctx)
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

func (s *Service) AddMonitor(ctx context.Context, req AddMonitorRequest) (domain.Monitor, error) {
	if req.Name == "" || req.Target == "" || req.Type == "" {
		return domain.Monitor{}, fmt.Errorf("name, type, and target are required")
	}
	switch req.Type {
	case domain.CheckHTTP, domain.CheckICMP, domain.CheckTCP:
	default:
		return domain.Monitor{}, fmt.Errorf("unsupported check type %q", req.Type)
	}
	if !domain.ValidInterval(req.Interval) && req.Interval != 0 {
		return domain.Monitor{}, fmt.Errorf("invalid interval %s", req.Interval)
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
	m := domain.Monitor{
		ID: domain.MonitorID(domain.NewID()), EndpointID: ep.ID, PrimaryGroup: gid,
		Name: req.Name, Type: req.Type, Params: req.Params,
		IntervalNs: int64(req.Interval), SpreadN: 1,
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
	spoolDeg := s.Spool != nil && s.Spool.Degraded()
	var rows []StatusRow
	for _, m := range monitors {
		st, _ := s.Store.GetAlertState(ctx, m.ID)
		ev := tree.ResolveInterval(m)
		ep := epByID[m.EndpointID]
		row := StatusRow{
			MonitorID: m.ID, Name: m.Name, Type: m.Type, Target: ep.Target,
			State: st.State, LastOutcome: st.LastOutcome, LastAt: st.LastAt,
			Interval: ev.Interval, IntervalSource: ev.Source,
			Paused: m.Paused, CollectorDegraded: spoolDeg,
		}
		if m.MaintenanceUntil != nil && m.MaintenanceUntil.After(time.Now().UTC()) {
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
		"spool_degraded": s.Spool != nil && s.Spool.Degraded(),
	}
	if s.Scheduler != nil {
		out["active_workers"] = s.Scheduler.Metrics.ActiveWorkers.Load()
		out["missed_work"] = s.Scheduler.Metrics.MissedWork.Load()
		out["probe_starts"] = s.Scheduler.Metrics.ProbeStarts.Load()
	}
	return out
}
