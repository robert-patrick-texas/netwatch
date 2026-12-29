package domain

import (
	"strings"
	"time"
	"unicode"
)

// Observation is one scheduled window result (single or spread aggregate).
// Schema is the shared contract between probes, spool, store, and clients.
type Observation struct {
	ID          ObservationID `json:"id"`
	MonitorID   MonitorID     `json:"monitor_id"`
	ScheduledAt time.Time     `json:"scheduled_at"` // UTC wall
	StartedAt   time.Time     `json:"started_at"`   // UTC wall
	FinishedAt  time.Time     `json:"finished_at"`  // UTC wall
	// ElapsedNs is monotonic duration of the check (not wall).
	ElapsedNs int64 `json:"elapsed_ns"`

	Outcome Outcome `json:"outcome"`
	Message string  `json:"message,omitempty"`

	// Spread / single probe counters
	Sent           int     `json:"sent"`
	OK             int     `json:"ok"`
	Timeouts       int     `json:"timeouts"`
	NeverAttempted int     `json:"never_attempted"`
	RTTsNs         []int64 `json:"rtts_ns,omitempty"` // successful only
	// JitterNs is RFC 3550 interarrival jitter over successful RTTs (nanoseconds).
	JitterNs int64 `json:"jitter_ns,omitempty"`

	// HTTP-ish optional fields
	HTTPStatus int    `json:"http_status,omitempty"`
	ResolvedIP string `json:"resolved_ip,omitempty"`

	// CollectorSelf is true for collector-health observations (not target).
	CollectorSelf bool `json:"collector_self,omitempty"`
	// SpoolSeq is set by the spool layer for contiguous checkpointing (optional on wire).
	SpoolSeq uint64 `json:"spool_seq,omitempty"`
}

// EffectiveValue is a monitor's interval after inheritance: the monitor's own,
// else the nearest group's, else the default. Source says which.
type EffectiveValue struct {
	Interval time.Duration `json:"interval"`
	Source   string        `json:"source"` // monitor|group:<id>|default
}

// Latest is the last result of a monitor, with the outcomes before it.
type Latest struct {
	MonitorID     MonitorID
	FinishedAt    time.Time
	Outcome       Outcome
	Message       string
	RTTsNs        []int64
	JitterNs      int64
	CollectorSelf bool
	Recent        []Outcome // oldest first, up to this result; OutcomeNotRun for each with CollectorSelf
}

// maxMessage is how many characters of a message are kept. Each row of the status
// list carries one.
const maxMessage = 500

// CleanMessage makes a message fit to store and to show. A target can put
// anything in it: a NUL, which PostgreSQL does not take, a sequence that controls
// the reader's terminal, or a megabyte of text.
func CleanMessage(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, s)
	n := 0
	for i := range s {
		if n++; n > maxMessage {
			return s[:i] + "…"
		}
	}
	return s
}
