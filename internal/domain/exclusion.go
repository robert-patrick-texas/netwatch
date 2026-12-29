package domain

import "time"

// ExclusionKind says why a time does not count in availability.
type ExclusionKind string

const (
	ExclusionPause       ExclusionKind = "pause"
	ExclusionMaintenance ExclusionKind = "maintenance"
)

// Exclusion is one pause or one maintenance window of a monitor, as [Start, End).
type Exclusion struct {
	MonitorID MonitorID     `json:"monitor_id"`
	Kind      ExclusionKind `json:"kind"`
	Start     time.Time     `json:"start"`
	// End is nil while a pause lasts. A maintenance window has its planned end
	// from the start.
	End *time.Time `json:"end,omitempty"`
}
