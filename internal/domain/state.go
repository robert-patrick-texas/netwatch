package domain

import "time"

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

// ValidInterval reports whether d is an allowed interval.
func ValidInterval(d time.Duration) bool {
	for _, a := range AllowedIntervals {
		if d == a {
			return true
		}
	}
	return false
}

// IPFamily selects address resolution preference.
type IPFamily string

const (
	IPAny IPFamily = "any"
	IPv4  IPFamily = "ipv4"
	IPv6  IPFamily = "ipv6"
)
