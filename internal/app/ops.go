package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"netwatch/internal/auth"
	"netwatch/internal/config"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
)

// OpsStore is the M3 persistence surface (tokens, incidents, notify, status pages).
type OpsStore interface {
	ListTokens(ctx context.Context) ([]domain.APIToken, error)
	PutToken(ctx context.Context, t domain.APIToken) error
	GetTokenByHash(ctx context.Context, hash string) (domain.APIToken, error)
	RevokeToken(ctx context.Context, id string) error
	TouchToken(ctx context.Context, id string, at time.Time) error

	OpenIncident(ctx context.Context, inc domain.Incident) error
	ResolveIncident(ctx context.Context, id string, at time.Time) error
	ListOpenIncidents(ctx context.Context) ([]domain.Incident, error)
	ListIncidents(ctx context.Context, monitorID domain.MonitorID, limit int) ([]domain.Incident, error)
	FindOpenIncident(ctx context.Context, monitorID domain.MonitorID) (domain.Incident, error)

	UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) error
	ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error)
	GetNotifyChannel(ctx context.Context, id string) (domain.NotifyChannel, error)
	EnqueueOutbox(ctx context.Context, item domain.NotifyOutboxItem) error
	ListDueOutbox(ctx context.Context, now time.Time, limit int) ([]domain.NotifyOutboxItem, error)
	MarkOutboxDelivered(ctx context.Context, id string, at time.Time) error
	MarkOutboxRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string) error
	MarkOutboxDeadLetter(ctx context.Context, id string, at time.Time, lastErr string) error

	UpsertStatusPage(ctx context.Context, sp domain.StatusPage) error
	GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error)
	ListStatusPages(ctx context.Context) ([]domain.StatusPage, error)
	DeleteStatusPage(ctx context.Context, id string) error
	ClearExpiredMaintenance(ctx context.Context, now time.Time) ([]domain.MonitorID, error)
}

func (s *Service) ops() (OpsStore, error) {
	if o, ok := s.Store.(OpsStore); ok {
		return o, nil
	}
	return nil, fmt.Errorf("store does not support ops")
}

func (s *Service) Auther() *auth.Auther {
	o, err := s.ops()
	if err != nil {
		return nil
	}
	return &auth.Auther{Store: o, RequireAuth: s.RequireAuth}
}

// CreateToken mints an API token (admin).
func (s *Service) CreateToken(ctx context.Context, name string, role domain.Role) (domain.APIToken, string, error) {
	a := s.Auther()
	if a == nil {
		return domain.APIToken{}, "", fmt.Errorf("auth unavailable")
	}
	return a.CreateToken(ctx, name, role)
}

func (s *Service) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	o, err := s.ops()
	if err != nil {
		return nil, err
	}
	tokens, err := o.ListTokens(ctx)
	if err != nil {
		return nil, err
	}
	for i := range tokens {
		tokens[i].Hash = ""
	}
	return tokens, nil
}

func (s *Service) RevokeToken(ctx context.Context, id string) error {
	o, err := s.ops()
	if err != nil {
		return err
	}
	return o.RevokeToken(ctx, id)
}

// HandleStateChange opens/resolves incidents and enqueues notifications.
// Paused monitors and active maintenance windows suppress open/notify
// (measurements may still run under maintenance; alerts stay silent).
func (s *Service) HandleStateChange(ctx context.Context, m domain.Monitor, prev, next domain.CheckState, msg string) error {
	o, err := s.ops()
	if err != nil {
		return nil
	}
	now := s.now()
	if next == domain.StateDown || next == domain.StateDegraded {
		// Pause/maintenance suppress new opens only; recoveries still resolve.
		if m.Paused {
			return nil
		}
		if m.MaintenanceUntil != nil && m.MaintenanceUntil.After(now) {
			return nil
		}
		if prev == next {
			return nil
		}
		if existing, err := o.FindOpenIncident(ctx, m.ID); err == nil && existing.ID != "" {
			return nil
		}
		inc := domain.Incident{
			ID: string(domain.NewID()), MonitorID: m.ID, OpenedAt: now,
			State: next, Message: msg, DedupKey: string(m.ID) + ":" + string(next),
		}
		if err := o.OpenIncident(ctx, inc); err != nil {
			return err
		}
		return s.enqueueNotify(ctx, o, "open", inc, m)
	}
	if (prev == domain.StateDown || prev == domain.StateDegraded) && (next == domain.StateHealthy) {
		existing, err := o.FindOpenIncident(ctx, m.ID)
		if err != nil {
			return nil
		}
		_ = o.ResolveIncident(ctx, existing.ID, now)
		existing.ResolvedAt = &now
		return s.enqueueNotify(ctx, o, "resolve", existing, m)
	}
	return nil
}

func (s *Service) enqueueNotify(ctx context.Context, o OpsStore, event string, inc domain.Incident, m domain.Monitor) error {
	channels, err := o.ListNotifyChannels(ctx)
	if err != nil {
		return err
	}
	payload := notify.MarshalPayload(notify.Payload{
		Event: event, IncidentID: inc.ID, MonitorID: string(m.ID),
		Monitor: m.Name, State: inc.State, Message: inc.Message, At: s.now(),
	})
	now := s.now()
	var errs []error
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		item := domain.NotifyOutboxItem{
			ID: string(domain.NewID()), ChannelID: ch.ID, IncidentID: inc.ID,
			Payload: string(payload), Attempts: 0, NextAttempt: now, CreatedAt: now,
		}
		if err := o.EnqueueOutbox(ctx, item); err != nil {
			errs = append(errs, fmt.Errorf("enqueue for channel %s: %w", ch.ID, err))
		}
	}
	return errors.Join(errs...)
}

// redacted is the value RedactSecrets puts in place of a secret.
const redacted = "***"

// MaxOutboxAttempts before dead-letter (no further delivery attempts).
const MaxOutboxAttempts = 8

// DrainOutbox delivers due notification items.
func (s *Service) DrainOutbox(ctx context.Context, reg *notify.Registry) error {
	o, err := s.ops()
	if err != nil || reg == nil {
		return err
	}
	now := s.now()
	items, err := o.ListDueOutbox(ctx, now, 50)
	if err != nil {
		return err
	}
	for _, item := range items {
		fail := func(msg string, backoff time.Duration) {
			next := item.Attempts + 1
			if next >= MaxOutboxAttempts {
				_ = o.MarkOutboxDeadLetter(ctx, item.ID, now, msg)
				return
			}
			_ = o.MarkOutboxRetry(ctx, item.ID, next, now.Add(backoff), msg)
		}
		ch, err := o.GetNotifyChannel(ctx, item.ChannelID)
		if err != nil || !ch.Enabled {
			fail("channel missing/disabled", 5*time.Minute)
			continue
		}
		n, err := reg.Get(ch.Type)
		if err != nil {
			fail(err.Error(), time.Minute)
			continue
		}
		if err := n.Send(ctx, ch.Params, []byte(item.Payload)); err != nil {
			backoff := time.Duration(1<<min(item.Attempts, 6)) * time.Minute
			fail(err.Error(), backoff)
			continue
		}
		_ = o.MarkOutboxDelivered(ctx, item.ID, now)
	}
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (s *Service) UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) (domain.NotifyChannel, error) {
	o, err := s.ops()
	if err != nil {
		return ch, err
	}
	if ch.ID == "" {
		ch.ID = string(domain.NewID())
		ch.CreatedAt = s.now()
	} else if old, err := o.GetNotifyChannel(ctx, ch.ID); err == nil {
		// A client that read the channel back sees "***" for each secret.
		// Keep the stored secret when such a value comes back unchanged.
		for k, v := range ch.Params {
			if v == redacted {
				if prev, ok := old.Params[k]; ok {
					ch.Params[k] = prev
				}
			}
		}
		if ch.CreatedAt.IsZero() {
			ch.CreatedAt = old.CreatedAt
		}
	}
	if err := o.UpsertNotifyChannel(ctx, ch); err != nil {
		return ch, err
	}
	ch.Params = domain.RedactSecrets(ch.Params)
	return ch, nil
}

func (s *Service) ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error) {
	o, err := s.ops()
	if err != nil {
		return nil, err
	}
	chs, err := o.ListNotifyChannels(ctx)
	if err != nil {
		return nil, err
	}
	for i := range chs {
		chs[i].Params = domain.RedactSecrets(chs[i].Params)
	}
	return chs, nil
}

func (s *Service) UpsertStatusPage(ctx context.Context, sp domain.StatusPage) (domain.StatusPage, error) {
	o, err := s.ops()
	if err != nil {
		return sp, err
	}
	sp.Slug = strings.Trim(strings.ToLower(sp.Slug), "/")
	if sp.Slug == "" || sp.Title == "" {
		return sp, fmt.Errorf("slug and title required")
	}
	now := time.Now().UTC()
	if sp.ID == "" {
		sp.ID = string(domain.NewID())
		sp.CreatedAt = now
	}
	sp.UpdatedAt = now
	if err := o.UpsertStatusPage(ctx, sp); err != nil {
		return sp, err
	}
	return sp, nil
}

func (s *Service) ListStatusPages(ctx context.Context) ([]domain.StatusPage, error) {
	o, err := s.ops()
	if err != nil {
		return nil, err
	}
	return o.ListStatusPages(ctx)
}

func (s *Service) DeleteStatusPage(ctx context.Context, id string) error {
	o, err := s.ops()
	if err != nil {
		return err
	}
	return o.DeleteStatusPage(ctx, id)
}

// PublicStatusPage returns a redacted public view; errors if not public.
func (s *Service) PublicStatusPage(ctx context.Context, slug string) (domain.StatusPagePublic, error) {
	o, err := s.ops()
	if err != nil {
		return domain.StatusPagePublic{}, err
	}
	sp, err := o.GetStatusPageBySlug(ctx, strings.Trim(strings.ToLower(slug), "/"))
	if err != nil {
		return domain.StatusPagePublic{}, err
	}
	if !sp.Public {
		return domain.StatusPagePublic{}, fmt.Errorf("not found")
	}
	rows, err := s.ListStatus(ctx)
	if err != nil {
		return domain.StatusPagePublic{}, err
	}
	byID := map[domain.MonitorID]StatusRow{}
	for _, r := range rows {
		byID[r.MonitorID] = r
	}
	out := domain.StatusPagePublic{
		Slug: sp.Slug, Title: sp.Title, Branding: sp.Branding, IncidentNote: sp.IncidentNote,
	}
	for _, id := range sp.MonitorIDs {
		r, ok := byID[id]
		if !ok {
			continue
		}
		out.Monitors = append(out.Monitors, domain.StatusPageMonitor{
			Name: r.Name, State: r.State,
		})
	}
	return out, nil
}

func (s *Service) ListIncidents(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Incident, error) {
	o, err := s.ops()
	if err != nil {
		return nil, err
	}
	return o.ListIncidents(ctx, id, limit)
}

func (s *Service) ExpireMaintenance(ctx context.Context) ([]domain.MonitorID, error) {
	o, err := s.ops()
	if err != nil {
		return nil, err
	}
	return o.ClearExpiredMaintenance(ctx, time.Now().UTC())
}

// ImportConfig applies a validated import document.
func (s *Service) ImportConfig(ctx context.Context, doc config.ImportDoc) ([]config.RowResult, error) {
	var results []config.RowResult
	// Groups first.
	existingGroups, err := s.Store.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	byName := map[string]domain.Group{}
	planned := map[string]bool{} // groups a preview would create
	for _, g := range existingGroups {
		byName[g.Name] = g
	}
	for _, ig := range doc.Groups {
		key := ig.Name
		if ig.Delete {
			results = append(results, config.RowResult{Kind: "group", Key: key, Action: "skip", Message: "group delete not supported yet"})
			continue
		}
		if _, ok := byName[ig.Name]; ok {
			results = append(results, config.RowResult{Kind: "group", Key: key, Action: "skip", Message: "exists"})
			continue
		}
		var parent domain.GroupID
		if ig.Parent != "" {
			p, ok := byName[ig.Parent]
			if !ok && !planned[ig.Parent] {
				results = append(results, config.RowResult{Kind: "group", Key: key, Action: "error", Message: "parent not found"})
				continue
			}
			parent = p.ID
		}
		iv, err := config.ParseInterval(ig.Interval)
		if err != nil {
			results = append(results, config.RowResult{Kind: "group", Key: key, Action: "error", Message: err.Error()})
			continue
		}
		if doc.Preview {
			planned[ig.Name] = true
			results = append(results, config.RowResult{Kind: "group", Key: key, Action: "create"})
			continue
		}
		g, err := s.CreateGroup(ctx, ig.Name, parent, iv)
		if err != nil {
			results = append(results, config.RowResult{Kind: "group", Key: key, Action: "error", Message: err.Error()})
			continue
		}
		byName[g.Name] = g
		results = append(results, config.RowResult{Kind: "group", Key: key, Action: "create"})
	}

	mons, err := s.Store.ListMonitors(ctx)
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
	existingMon := map[string]domain.Monitor{}
	for _, m := range mons {
		ep := epByID[m.EndpointID]
		existingMon[config.MonitorKey(m.Name, m.Type, ep.Target)] = m
	}

	for _, im := range doc.Monitors {
		key := config.MonitorKey(im.Name, im.Type, im.Target)
		if im.Delete {
			results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "skip", Message: "monitor delete not supported yet"})
			continue
		}
		if _, ok := existingMon[key]; ok {
			results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "skip", Message: "exists (idempotent)"})
			continue
		}
		iv, err := config.ParseInterval(im.Interval)
		if err != nil {
			results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "error", Message: err.Error()})
			continue
		}
		var gid domain.GroupID
		if im.Group != "" {
			g, ok := byName[im.Group]
			if !ok && !planned[im.Group] {
				results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "error", Message: "group not found"})
				continue
			}
			gid = g.ID
		}
		req := AddMonitorRequest{
			Name: im.Name, Type: im.Type, Target: im.Target, Interval: iv,
			SpreadN: im.SpreadN, Params: im.Params, GroupID: gid,
		}
		if doc.Preview {
			if err := checkAddMonitor(req); err != nil {
				results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "error", Message: err.Error()})
				continue
			}
			results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "create"})
			continue
		}
		_, err = s.AddMonitor(ctx, req)
		if err != nil {
			results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "error", Message: err.Error()})
			continue
		}
		results = append(results, config.RowResult{Kind: "monitor", Key: key, Action: "create"})
	}
	return results, nil
}
