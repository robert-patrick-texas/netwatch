package store

import (
	"context"
	"time"

	"netwatch/internal/domain"
)

// Store keeps the inventory, the results and the operations data. SQLite and
// Postgres implement it, with the same behavior.
//
// A Get or Find method returns sql.ErrNoRows when no row matches. ErrNotFound
// comes from UpdateMonitor, DeleteMonitor, DeleteGroup, SetPaused,
// SetMaintenance and RevokeToken for an unknown ID. Any other write by ID then
// changes nothing. Lists come in a fixed order, and a list is nil when it is empty.
type Store interface {
	Close() error
	Migrate(ctx context.Context) error
	// InTx stores all that fn writes, or nothing when fn returns an error. fn
	// uses the store it gets, not this one.
	InTx(ctx context.Context, fn func(Store) error) error

	// Inventory.
	UpsertHost(ctx context.Context, h domain.Host) error
	UpsertEndpoint(ctx context.Context, e domain.Endpoint) error
	GetEndpoint(ctx context.Context, id domain.EndpointID) (domain.Endpoint, error)
	ListEndpoints(ctx context.Context) ([]domain.Endpoint, error)
	EnsureRootGroup(ctx context.Context) (domain.GroupID, error)
	UpsertGroup(ctx context.Context, g domain.Group) error
	ListGroups(ctx context.Context) ([]domain.Group, error)
	// DeleteGroup returns ErrGroupInUse while the group holds a monitor or a group.
	DeleteGroup(ctx context.Context, id domain.GroupID) error
	UpsertMonitor(ctx context.Context, m domain.Monitor) error
	// UpdateMonitor writes the settings of m and the target and IP family of ep.
	// It never writes the type, the pause or the maintenance.
	UpdateMonitor(ctx context.Context, m domain.Monitor, ep domain.Endpoint) error
	// DeleteMonitor removes the monitor with its history.
	DeleteMonitor(ctx context.Context, id domain.MonitorID) error
	GetMonitor(ctx context.Context, id domain.MonitorID) (domain.Monitor, error)
	ListMonitors(ctx context.Context) ([]domain.Monitor, error)

	// Pause and maintenance. Both setters also keep the history that ListExclusions returns.
	SetPaused(ctx context.Context, id domain.MonitorID, paused bool) error
	SetMaintenance(ctx context.Context, id domain.MonitorID, until *time.Time) error
	ClearExpiredMaintenance(ctx context.Context, now time.Time) ([]domain.MonitorID, error)
	ListExclusions(ctx context.Context, id domain.MonitorID, from, to time.Time) ([]domain.Exclusion, error)

	// Results. A write for a monitor that does not exist stores nothing and
	// returns ErrNoMonitor.
	// ApplyObservation also adds obs to its latency bucket. One that is stored
	// already changes nothing. It reports whether obs was new.
	ApplyObservation(ctx context.Context, obs domain.Observation) (bool, error)
	ListObservations(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Observation, error)
	ListObservationsBetween(ctx context.Context, id domain.MonitorID, from, to time.Time) ([]domain.Observation, error)
	ListObservationsBefore(ctx context.Context, id domain.MonitorID, t time.Time, limit int) ([]domain.Observation, error)
	// ListLatest returns the last result of each monitor that has one, with the
	// outcomes of its last n results.
	ListLatest(ctx context.Context, n int) ([]domain.Latest, error)
	PutAlertState(ctx context.Context, s domain.AlertState) error
	GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error)
	ListAlertStates(ctx context.Context) ([]domain.AlertState, error)

	// History.
	ListBuckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]domain.LatencyBucket, error)
	// PurgeRetention deletes what is too old. Before that, it builds the 15m
	// bucket of each window that is over and has none.
	PurgeRetention(ctx context.Context, now time.Time) error

	// API tokens.
	PutToken(ctx context.Context, t domain.APIToken) error
	GetTokenByHash(ctx context.Context, hash string) (domain.APIToken, error)
	ListTokens(ctx context.Context) ([]domain.APIToken, error)
	RevokeToken(ctx context.Context, id string) error
	TouchToken(ctx context.Context, id string, at time.Time) error

	// Incidents. OpenIncident returns ErrNoMonitor for a monitor that does not exist.
	OpenIncident(ctx context.Context, inc domain.Incident) error
	ResolveIncident(ctx context.Context, id string, at time.Time) error
	SetIncidentState(ctx context.Context, id string, state domain.CheckState, message string) error
	FindOpenIncident(ctx context.Context, id domain.MonitorID) (domain.Incident, error)
	ListIncidents(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Incident, error)

	// Notifications.
	UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) error
	GetNotifyChannel(ctx context.Context, id string) (domain.NotifyChannel, error)
	ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error)
	// EnqueueOutbox changes nothing when an item with this ID is there already.
	EnqueueOutbox(ctx context.Context, item domain.NotifyOutboxItem) error
	// LastNotice returns the payload of the last notice of the incident that was
	// queued, or "" when there was none.
	LastNotice(ctx context.Context, incidentID string) (payload string, err error)
	// ListDueOutbox returns the items to send, at most limit for each channel. An
	// item is not due while an older one of its incident and channel waits: else
	// people could hear of the end of an incident before its start. One that names
	// no incident waits for no other.
	ListDueOutbox(ctx context.Context, now time.Time, limit int) ([]domain.NotifyOutboxItem, error)
	MarkOutboxDelivered(ctx context.Context, id string, at time.Time) error
	MarkOutboxRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string) error
	MarkOutboxDeadLetter(ctx context.Context, id string, at time.Time, lastErr string) error

	// Status pages.
	UpsertStatusPage(ctx context.Context, sp domain.StatusPage) error
	GetStatusPageBySlug(ctx context.Context, slug string) (domain.StatusPage, error)
	ListStatusPages(ctx context.Context) ([]domain.StatusPage, error)
	DeleteStatusPage(ctx context.Context, id string) error
}
