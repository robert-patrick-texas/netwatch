package store

import (
	"context"
	"time"

	"netwatch/internal/domain"
)

// Store is the acknowledgment boundary after spool durable accept.
type Store interface {
	Close() error
	Migrate(ctx context.Context) error

	UpsertHost(ctx context.Context, h domain.Host) error
	UpsertEndpoint(ctx context.Context, e domain.Endpoint) error
	UpsertGroup(ctx context.Context, g domain.Group) error
	UpsertMonitor(ctx context.Context, m domain.Monitor) error
	GetMonitor(ctx context.Context, id domain.MonitorID) (domain.Monitor, error)
	ListMonitors(ctx context.Context) ([]domain.Monitor, error)
	ListGroups(ctx context.Context) ([]domain.Group, error)
	ListEndpoints(ctx context.Context) ([]domain.Endpoint, error)
	ListHosts(ctx context.Context) ([]domain.Host, error)
	GetEndpoint(ctx context.Context, id domain.EndpointID) (domain.Endpoint, error)

	ApplyObservation(ctx context.Context, obs domain.Observation) error
	ListObservations(ctx context.Context, monitorID domain.MonitorID, limit int) ([]domain.Observation, error)

	GetAlertState(ctx context.Context, id domain.MonitorID) (domain.AlertState, error)
	PutAlertState(ctx context.Context, s domain.AlertState) error

	SetPaused(ctx context.Context, id domain.MonitorID, paused bool) error
	SetMaintenance(ctx context.Context, id domain.MonitorID, until *time.Time) error
}
