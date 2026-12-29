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
	ListHosts(ctx context.Context) ([]domain.Host, error)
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
	ApplyObservation(ctx context.Context, obs domain.Observation) error
	// ApplyObservationRollup also merges b, in one transaction, only when obs
	// is new. It reports whether obs was new.
	ApplyObservationRollup(ctx context.Context, obs domain.Observation, b domain.LatencyBucket) (bool, error)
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
	MergeRollup(ctx context.Context, b domain.LatencyBucket) error
	ListBuckets(ctx context.Context, id domain.MonitorID, kind domain.BucketKind, from, to time.Time) ([]domain.LatencyBucket, error)
	Compact15m(ctx context.Context, id domain.MonitorID, t time.Time) error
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
	FindOpenIncident(ctx context.Context, id domain.MonitorID) (domain.Incident, error)
	ListOpenIncidents(ctx context.Context) ([]domain.Incident, error)
	ListIncidents(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Incident, error)

	// Notifications.
	UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) error
	GetNotifyChannel(ctx context.Context, id string) (domain.NotifyChannel, error)
	ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error)
	// EnqueueOutbox changes nothing when an item with this ID is there already.
	EnqueueOutbox(ctx context.Context, item domain.NotifyOutboxItem) error
	// HasNotice reports whether any notice of the incident was ever queued.
	HasNotice(ctx context.Context, incidentID string) (bool, error)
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
