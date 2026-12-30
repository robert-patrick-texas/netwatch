package domain

import (
	"slices"
	"time"
)

// CheckState is the derived health of a monitor from observations.
type CheckState string

const (
	StateHealthy  CheckState = "healthy"
	StateDegraded CheckState = "degraded"
	StateDown     CheckState = "down"
	StateUnknown  CheckState = "unknown"
	StateStale    CheckState = "stale"
)

// Outcome is the raw result of one probe window.
type Outcome string

const (
	OutcomeOK       Outcome = "ok"
	OutcomeFail     Outcome = "fail"
	OutcomeTimeout  Outcome = "timeout"
	OutcomeError    Outcome = "error"
	OutcomeDegraded Outcome = "degraded"

	// OutcomeNotRun stands in Latest.Recent for a check that netwatch itself could
	// not run (CollectorSelf). It says nothing about the target. The stored result
	// of such a check has another outcome, mostly OutcomeError.
	OutcomeNotRun Outcome = "not_run"
)

// CheckType identifies the probe implementation.
type CheckType string

const (
	CheckHTTP CheckType = "http"
	CheckICMP CheckType = "icmp"
	CheckTCP  CheckType = "tcp"
	CheckTLS  CheckType = "tls"
	CheckDNS  CheckType = "dns"
	CheckSSH  CheckType = "ssh"
	CheckSNMP CheckType = "snmp"
)

// AllowedIntervals are the supported schedule intervals.
var AllowedIntervals = []time.Duration{
	10 * time.Second,
	30 * time.Second,
	time.Minute,
	5 * time.Minute,
	10 * time.Minute,
	15 * time.Minute,
}

// DefaultInterval is 1m.
const DefaultInterval = time.Minute

// CheckInterval refuses an interval that the scheduler does not have. 0 means "inherit".
func CheckInterval(d time.Duration) error {
	if d != 0 && !slices.Contains(AllowedIntervals, d) {
		return Invalidf("invalid interval %s: use 10s, 30s, 1m, 5m, 10m or 15m", d)
	}
	return nil
}

// IPFamily selects address resolution preference.
type IPFamily string

const (
	IPAny IPFamily = "any"
	IPv4  IPFamily = "ipv4"
	IPv6  IPFamily = "ipv6"
)
