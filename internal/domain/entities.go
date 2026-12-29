package domain

import (
	"slices"
	"time"
)

// Host is a named identity that owns endpoints.
type Host struct {
	ID        HostID    `json:"id"`
	Name      string    `json:"name"`
	Tags      []string  `json:"tags,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Endpoint is a resolvable target address or URL.
type Endpoint struct {
	ID        EndpointID `json:"id"`
	HostID    HostID     `json:"host_id"`
	Name      string     `json:"name"`
	Target    string     `json:"target"` // host, host:port, or URL
	IPFamily  IPFamily   `json:"ip_family"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// Group is a node in the policy/display tree.
type Group struct {
	ID       GroupID  `json:"id"`
	ParentID *GroupID `json:"parent_id,omitempty"`
	Name     string   `json:"name"`
	// IntervalNs when >0 is an explicit interval override for descendants.
	// Zero means unset (inherit). Negative is not used; clear = delete override via API.
	IntervalNs int64    `json:"interval_ns,omitempty"`
	Tags       []string `json:"tags,omitempty"`
}

// RootGroup is the name of the group that is always there. The daemon finds it
// by this name at each start, so it must keep it.
const RootGroup = "root"

// IsRoot reports whether g is the root group.
func (g Group) IsRoot() bool { return g.Name == RootGroup && g.ParentID == nil }

// GroupInUse reports whether a group still holds a group or a monitor. A monitor
// that only shows in the group counts too.
func GroupInUse(id GroupID, groups []Group, monitors []Monitor) bool {
	return slices.ContainsFunc(groups, func(g Group) bool { return g.ParentID != nil && *g.ParentID == id }) ||
		slices.ContainsFunc(monitors, func(m Monitor) bool { return m.PrimaryGroup == id || slices.Contains(m.DisplayGroups, id) })
}

// BoolSetting distinguishes unset / explicit true / explicit false.
type BoolSetting struct {
	Set   bool `json:"set"`
	Value bool `json:"value"`
}

// Monitor binds one endpoint to one check type and parameters.
type Monitor struct {
	ID            MonitorID         `json:"id"`
	EndpointID    EndpointID        `json:"endpoint_id"`
	PrimaryGroup  GroupID           `json:"primary_group_id"`
	DisplayGroups []GroupID         `json:"display_group_ids,omitempty"`
	Name          string            `json:"name"`
	Type          CheckType         `json:"type"`
	Params        map[string]string `json:"params,omitempty"`
	// IntervalNs explicit override; 0 = unset (inherit).
	IntervalNs int64 `json:"interval_ns,omitempty"`
	TimeoutNs  int64 `json:"timeout_ns,omitempty"` // 0 = min(interval, 10s) default at runtime
	// SpreadN: 0 or 1 = single probe; >1 = spread mode, N probes across each interval.
	SpreadN          int        `json:"spread_n,omitempty"`
	FailThreshold    int        `json:"fail_threshold,omitempty"`
	RecoverThreshold int        `json:"recover_threshold,omitempty"`
	Paused           bool       `json:"paused"`
	MaintenanceUntil *time.Time `json:"maintenance_until,omitempty"`
	Tags             []string   `json:"tags,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// MonitorSpec is the resolved view passed to a Probe.
type MonitorSpec struct {
	MonitorID      MonitorID
	Name           string
	Type           CheckType
	Target         string
	IPFamily       IPFamily
	Params         map[string]string
	Interval       time.Duration
	Timeout        time.Duration
	SpreadN        int
	IntervalSource string // "monitor" | "group" | "default"
}

// AlertState is persisted consecutive-counter state for a monitor.
type AlertState struct {
	MonitorID       MonitorID  `json:"monitor_id"`
	State           CheckState `json:"state"`
	ConsecutiveFail int        `json:"consecutive_fail"`
	ConsecutiveOK   int        `json:"consecutive_ok"`
	LastOutcome     Outcome    `json:"last_outcome"`
	LastAt          time.Time  `json:"last_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}
