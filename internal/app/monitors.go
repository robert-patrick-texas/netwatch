package app

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
	"netwatch/internal/policy"
	"netwatch/internal/probe"
	"netwatch/internal/store"
)

const (
	// minTimeout catches a timeout in the wrong unit: "5" is 5 nanoseconds.
	minTimeout = time.Millisecond
	// maxCount limits the probes of an interval, and the two thresholds.
	maxCount = 1000
)

// AddMonitorRequest creates host+endpoint+monitor in one shot. A field that is
// left out gets its default.
type AddMonitorRequest struct {
	Name             string            `json:"name"`
	Type             domain.CheckType  `json:"type"`
	Target           string            `json:"target"`
	GroupID          domain.GroupID    `json:"group_id,omitempty"`
	Interval         time.Duration     `json:"interval,omitempty"`
	Timeout          time.Duration     `json:"timeout,omitempty"`
	Params           map[string]string `json:"params,omitempty"`
	IPFamily         domain.IPFamily   `json:"ip_family,omitempty"`
	HostName         string            `json:"host_name,omitempty"`
	SpreadN          int               `json:"spread_n,omitempty"`
	FailThreshold    int               `json:"fail_threshold,omitempty"`
	RecoverThreshold int               `json:"recover_threshold,omitempty"`
	Tags             []string          `json:"tags,omitempty"`
}

// MonitorConfig is the settings of a monitor. Its secrets are redacted.
type MonitorConfig struct {
	ID               domain.MonitorID  `json:"id"`
	Name             string            `json:"name"`
	Type             domain.CheckType  `json:"type"`
	Target           string            `json:"target"`
	IPFamily         domain.IPFamily   `json:"ip_family"`
	GroupID          domain.GroupID    `json:"group_id"`
	Interval         time.Duration     `json:"interval"` // 0: the group's
	Timeout          time.Duration     `json:"timeout"`  // 0: the default
	SpreadN          int               `json:"spread_n"`
	FailThreshold    int               `json:"fail_threshold"`
	RecoverThreshold int               `json:"recover_threshold"`
	Params           map[string]string `json:"params"`
	Tags             []string          `json:"tags"`
	Paused           bool              `json:"paused"`
	MaintenanceUntil *time.Time        `json:"maintenance_until"`
}

// MonitorPatch names the settings to change. Nil means unchanged.
type MonitorPatch struct {
	Name             *string          `json:"name,omitempty"`
	Target           *string          `json:"target,omitempty"`
	IPFamily         *domain.IPFamily `json:"ip_family,omitempty"`
	GroupID          *domain.GroupID  `json:"group_id,omitempty"`
	Interval         *time.Duration   `json:"interval,omitempty"`
	Timeout          *time.Duration   `json:"timeout,omitempty"`
	SpreadN          *int             `json:"spread_n,omitempty"`
	FailThreshold    *int             `json:"fail_threshold,omitempty"`
	RecoverThreshold *int             `json:"recover_threshold,omitempty"`
	// Params replaces every parameter. The value "***" keeps the stored one.
	Params *map[string]string `json:"params,omitempty"`
	Tags   *[]string          `json:"tags,omitempty"`
	// Type is here to refuse a change of it: the history would mix two checks.
	Type *domain.CheckType `json:"type,omitempty"`
}

// newMonitor is a monitor that is checked and not yet stored.
type newMonitor struct {
	host     domain.Host
	endpoint domain.Endpoint
	monitor  domain.Monitor
}

// buildMonitor makes the monitor that req asks for, or says what is wrong with it.
func (s *Service) buildMonitor(req AddMonitorRequest, groups []domain.Group) (newMonitor, error) {
	now := s.now()
	h := domain.Host{ID: domain.HostID(domain.NewID()), Name: req.HostName, CreatedAt: now, UpdatedAt: now}
	ep := domain.Endpoint{
		ID: domain.EndpointID(domain.NewID()), HostID: h.ID,
		Target: req.Target, IPFamily: req.IPFamily, CreatedAt: now, UpdatedAt: now,
	}
	m := domain.Monitor{
		ID: domain.MonitorID(domain.NewID()), EndpointID: ep.ID, PrimaryGroup: req.GroupID,
		Name: req.Name, Type: req.Type, Params: req.Params, Tags: req.Tags,
		IntervalNs: int64(req.Interval), TimeoutNs: int64(req.Timeout), SpreadN: req.SpreadN,
		FailThreshold: req.FailThreshold, RecoverThreshold: req.RecoverThreshold,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := keepSecrets(m.Params, nil); err != nil {
		return newMonitor{}, err
	}
	if err := cmp.Or(domain.CheckText("host name", h.Name), checkNoSignIn(m.Type, ep.Target)); err != nil {
		return newMonitor{}, err
	}
	if err := checkMonitor(&m, &ep, groups); err != nil {
		return newMonitor{}, err
	}
	ep.Name = m.Name
	if h.Name == "" {
		h.Name = m.Name
	}
	return newMonitor{h, ep, m}, nil
}

func (s *Service) storeMonitor(ctx context.Context, n newMonitor) error {
	return s.Store.InTx(ctx, func(tx store.Store) error {
		if err := tx.UpsertHost(ctx, n.host); err != nil {
			return err
		}
		if err := tx.UpsertEndpoint(ctx, n.endpoint); err != nil {
			return err
		}
		return tx.UpsertMonitor(ctx, n.monitor)
	})
}

// AddMonitor stores a new monitor. The scheduler takes it up by itself.
func (s *Service) AddMonitor(ctx context.Context, req AddMonitorRequest) (domain.Monitor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups, err := s.groups(ctx)
	if err != nil {
		return domain.Monitor{}, err
	}
	n, err := s.buildMonitor(req, groups)
	if err != nil {
		return domain.Monitor{}, err
	}
	return n.monitor, s.storeMonitor(ctx, n)
}

// MonitorConfig returns the settings of a monitor.
func (s *Service) MonitorConfig(ctx context.Context, id domain.MonitorID) (MonitorConfig, error) {
	m, ep, err := s.monitor(ctx, id)
	if err != nil {
		return MonitorConfig{}, err
	}
	return configOf(m, ep), nil
}

func (s *Service) monitor(ctx context.Context, id domain.MonitorID) (domain.Monitor, domain.Endpoint, error) {
	m, err := s.Store.GetMonitor(ctx, id)
	if store.IsNotFound(err) {
		err = fmt.Errorf("monitor %w", store.ErrNotFound)
	}
	if err != nil {
		return m, domain.Endpoint{}, err
	}
	ep, err := s.Store.GetEndpoint(ctx, m.EndpointID)
	return m, ep, err
}

func configOf(m domain.Monitor, ep domain.Endpoint) MonitorConfig {
	c := MonitorConfig{
		ID: m.ID, Name: m.Name, Type: m.Type, Target: domain.RedactTarget(ep.Target), IPFamily: ep.IPFamily, GroupID: m.PrimaryGroup,
		Interval: time.Duration(m.IntervalNs), Timeout: time.Duration(m.TimeoutNs),
		SpreadN: m.SpreadN, FailThreshold: m.FailThreshold, RecoverThreshold: m.RecoverThreshold,
		Params: domain.RedactSecrets(m.Params), Tags: m.Tags, Paused: m.Paused, MaintenanceUntil: m.MaintenanceUntil,
	}
	if c.Params == nil {
		c.Params = map[string]string{}
	}
	return c
}

// EditMonitor changes the settings that p names. The next check uses them.
func (s *Service) EditMonitor(ctx context.Context, id domain.MonitorID, p MonitorPatch) (MonitorConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ep, err := s.monitor(ctx, id)
	if err != nil {
		return MonitorConfig{}, err
	}
	groups, err := s.groups(ctx)
	if err != nil {
		return MonitorConfig{}, err
	}
	if p.Type != nil && *p.Type != m.Type {
		return MonitorConfig{}, domain.Invalidf("the type of a monitor cannot change from %s to %s: add a new monitor", m.Type, *p.Type)
	}
	from := ep.Target
	// A client that sends back the target it read does not change it.
	if p.Target != nil && strings.TrimSpace(*p.Target) != domain.RedactTarget(from) {
		ep.Target = *p.Target
	}
	kept := keptSecrets(m.Params, p.Params)
	if p.Params != nil {
		if err := keepSecrets(*p.Params, m.Params); err != nil {
			return MonitorConfig{}, err
		}
	}
	set(&m.Name, p.Name)
	set(&ep.IPFamily, p.IPFamily)
	set(&m.PrimaryGroup, p.GroupID)
	set(&m.IntervalNs, (*int64)(p.Interval))
	set(&m.TimeoutNs, (*int64)(p.Timeout))
	set(&m.SpreadN, p.SpreadN)
	set(&m.FailThreshold, p.FailThreshold)
	set(&m.RecoverThreshold, p.RecoverThreshold)
	set(&m.Params, p.Params)
	set(&m.Tags, p.Tags)
	if err := checkMonitor(&m, &ep, groups); err != nil {
		return MonitorConfig{}, err
	}
	if ep.Target != from {
		if err := cmp.Or(checkNoSignIn(m.Type, ep.Target), checkMove(m.Type, from, ep.Target, kept)); err != nil {
			return MonitorConfig{}, err
		}
	}
	if err := s.Store.UpdateMonitor(ctx, m, ep); err != nil {
		return MonitorConfig{}, err
	}
	return configOf(m, ep), nil
}

// set writes v to dst, unless v is nil.
func set[T any](dst, v *T) {
	if v != nil {
		*dst = *v
	}
}

// DeleteMonitor removes a monitor with its history, its incidents and the
// notifications that still wait. It tells no channel.
func (s *Service) DeleteMonitor(ctx context.Context, id domain.MonitorID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Store.DeleteMonitor(ctx, id)
}

// checkMonitor is the one validation of a monitor's settings, for add, edit and
// import. It also puts in the defaults: 0 or "" means the default everywhere.
func checkMonitor(m *domain.Monitor, ep *domain.Endpoint, groups []domain.Group) error {
	m.Name, ep.Target = strings.TrimSpace(m.Name), strings.TrimSpace(ep.Target)
	if m.Name == "" || ep.Target == "" || m.Type == "" {
		return domain.Invalidf("name, type, and target are required")
	}
	if err := cmp.Or(domain.CheckText("name", m.Name), domain.CheckText("target", ep.Target)); err != nil {
		return err
	}
	if err := checkTarget(m.Type, ep.Target, m.Params); err != nil {
		return err
	}
	switch ep.IPFamily {
	case "":
		ep.IPFamily = domain.IPAny
	case domain.IPAny, domain.IPv4, domain.IPv6:
	default:
		return domain.Invalidf("unknown IP family %q: use any, ipv4 or ipv6", ep.IPFamily)
	}

	if m.PrimaryGroup == "" {
		m.PrimaryGroup = rootOf(groups).ID
	}
	tree, _ := policy.TolerantTree(groups)
	if tree.Groups[m.PrimaryGroup] == nil {
		return domain.Invalidf("group %s not found", m.PrimaryGroup)
	}
	if err := domain.CheckInterval(time.Duration(m.IntervalNs)); err != nil {
		return err
	}
	if t := time.Duration(m.TimeoutNs); t != 0 && t < minTimeout {
		return domain.Invalidf("the timeout %s is too short: use %s or more", t, minTimeout)
	}
	if err := checkTimeout(*m, tree); err != nil {
		return err
	}
	for _, c := range []struct {
		name string
		n    *int
		def  int
	}{
		{"spread_n", &m.SpreadN, 1},
		{"fail_threshold", &m.FailThreshold, domain.DefaultFailThreshold},
		{"recover_threshold", &m.RecoverThreshold, domain.DefaultRecoverThreshold},
	} {
		if *c.n == 0 {
			*c.n = c.def
		}
		if *c.n < 1 || *c.n > maxCount {
			return domain.Invalidf("%s must be from 1 to %d", c.name, maxCount)
		}
	}
	var err error
	m.Tags, err = cleanTags(m.Tags)
	return err
}

// checkTarget refuses a type that netwatch does not have, and a target that no
// check of its type can reach. An SNMP check also needs a sign-in in params.
func checkTarget(typ domain.CheckType, target string, params map[string]string) error {
	switch typ {
	case domain.CheckHTTP:
		u, err := url.Parse(netutil.HTTPURL(target))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return domain.Invalidf("the target %q is not an http or https URL", target)
		}
	case domain.CheckTCP:
		if host, port, err := net.SplitHostPort(target); err != nil || host == "" || port == "" {
			return domain.Invalidf("the target %q needs a host and a port, such as example.com:443", target)
		}
	case domain.CheckSNMP:
		return probe.CheckSNMP(target, params)
	case domain.CheckICMP, domain.CheckTLS, domain.CheckDNS, domain.CheckSSH:
	default:
		return domain.Invalidf("unsupported check type %q", typ)
	}
	return nil
}

// checkNoSignIn refuses an http target such as http://user:password@host/. Who
// may read the status reads the target. Older versions took one, so a monitor
// that has it keeps it.
func checkNoSignIn(typ domain.CheckType, target string) error {
	if u, err := url.Parse(netutil.HTTPURL(target)); typ == domain.CheckHTTP && err == nil && u.User != nil {
		return domain.Invalidf("the target %q holds a sign-in, which every reader would see: put it in the parameter \"authorization\"", domain.RedactTarget(target))
	}
	return nil
}

// keptSecrets names the stored secrets that an edit to params keeps. Nil params
// keep all.
func keptSecrets(stored map[string]string, params *map[string]string) (names []string) {
	for k, v := range domain.RedactSecrets(stored) {
		if v == domain.Redacted && (params == nil || (*params)[k] == domain.Redacted) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

// checkMove refuses a new target on another server while the monitor keeps a
// secret that only the old one may get. Else a user who may edit a monitor could
// read its secrets, which the API hides from everyone.
func checkMove(typ domain.CheckType, from, to string, kept []string) error {
	if len(kept) == 0 || serverOf(typ, from) == serverOf(typ, to) {
		return nil
	}
	return domain.Invalidf("the new target is another server: enter these parameters again, or remove them: %s", strings.Join(kept, ", "))
}

// serverOf returns the scheme, host and port of an http target, the host and port
// of an snmp target, and any other target as it is.
func serverOf(typ domain.CheckType, target string) string {
	if typ == domain.CheckSNMP {
		return strings.ToLower(netutil.JoinHostPort(target, "161"))
	}
	u, err := url.Parse(netutil.HTTPURL(target))
	if typ != domain.CheckHTTP || err != nil {
		return target
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// checkTimeout refuses a timeout that the next check would cut off.
func checkTimeout(m domain.Monitor, tree *policy.Tree) error {
	interval := tree.ResolveInterval(m).Interval
	if t := time.Duration(m.TimeoutNs); t > interval {
		return domain.Invalidf("monitor %q: the timeout %s is longer than the interval %s", m.Name, t, interval)
	}
	return nil
}

// cleanTags drops empty and repeated tags. The CLI and the web UI separate tags
// with commas, so a tag cannot hold one.
func cleanTags(tags []string) ([]string, error) {
	var out []string
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if strings.Contains(t, ",") {
			return nil, domain.Invalidf("the tag %q holds a comma", t)
		}
		if err := domain.CheckText("tag", t); err != nil {
			return nil, err
		}
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// keepSecrets puts the stored value back for each "***" in params: a client
// that read the parameters has only that. It refuses one with nothing stored,
// or "***" would become the secret.
func keepSecrets(params, stored map[string]string) error {
	for k, v := range params {
		if v != domain.Redacted {
			continue
		}
		old, ok := stored[k]
		if !ok {
			return domain.Invalidf("the parameter %q is %s, and no value is stored for it", k, v)
		}
		params[k] = old
	}
	return nil
}
