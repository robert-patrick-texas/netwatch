package domain

import (
	"strings"
	"time"
)

// Role controls API authorization.
type Role string

const (
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
	RoleAdmin    Role = "admin"
)

// CanRead is true for any authenticated role (and local peer-cred admin).
func (r Role) CanRead() bool {
	return r == RoleViewer || r == RoleOperator || r == RoleAdmin
}

// CanWrite is true for operator and admin mutations.
func (r Role) CanWrite() bool {
	return r == RoleOperator || r == RoleAdmin
}

// CanAdmin is true for token/status-page/import admin ops.
func (r Role) CanAdmin() bool {
	return r == RoleAdmin
}

// APIToken is a revocable credential (secret shown once at create).
type APIToken struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Role      Role       `json:"role"`
	Hash      string     `json:"-"` // sha256 hex of secret; never exported
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	LastUsed  *time.Time `json:"last_used_at,omitempty"`
}

// Incident tracks an alert lifecycle for a monitor.
type Incident struct {
	ID         string     `json:"id"`
	MonitorID  MonitorID  `json:"monitor_id"`
	OpenedAt   time.Time  `json:"opened_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	State      CheckState `json:"state"` // down/degraded at open
	Message    string     `json:"message,omitempty"`
	DedupKey   string     `json:"dedup_key"`
}

// NotifyChannel is a delivery destination.
type NotifyChannel struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Type      string            `json:"type"`             // webhook|ntfy|smtp|slack|discord|telegram
	Params    map[string]string `json:"params,omitempty"` // secrets redacted on read
	Enabled   bool              `json:"enabled"`
	CreatedAt time.Time         `json:"created_at"`
}

// NotifyOutboxItem is a durable delivery attempt.
type NotifyOutboxItem struct {
	ID          string     `json:"id"`
	ChannelID   string     `json:"channel_id"`
	IncidentID  string     `json:"incident_id"`
	Payload     string     `json:"payload"`
	Attempts    int        `json:"attempts"`
	NextAttempt time.Time  `json:"next_attempt"`
	LastError   string     `json:"last_error,omitempty"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// StatusPage is a published (possibly public) view of selected monitors.
type StatusPage struct {
	ID           string      `json:"id"`
	Slug         string      `json:"slug"`
	Title        string      `json:"title"`
	Public       bool        `json:"public"`
	Branding     string      `json:"branding,omitempty"`
	IncidentNote string      `json:"incident_note,omitempty"`
	MonitorIDs   []MonitorID `json:"monitor_ids"`
	CreatedAt    time.Time   `json:"created_at"`
	UpdatedAt    time.Time   `json:"updated_at"`
}

// StatusPagePublic is the public-safe projection (no internal IDs beyond slug).
type StatusPagePublic struct {
	Slug         string              `json:"slug"`
	Title        string              `json:"title"`
	Branding     string              `json:"branding,omitempty"`
	IncidentNote string              `json:"incident_note,omitempty"`
	Monitors     []StatusPageMonitor `json:"monitors"`
}

// StatusPageMonitor is a redacted public monitor row.
type StatusPageMonitor struct {
	Name  string     `json:"name"`
	State CheckState `json:"state"`
	// No target, IDs, messages, or collector internals.
}

// Redacted is what a client sees in place of a secret.
const Redacted = "***"

// RedactSecrets strips known secret keys from params maps for API responses.
func RedactSecrets(params map[string]string) map[string]string {
	if params == nil {
		return nil
	}
	out := make(map[string]string, len(params))
	for k, v := range params {
		lk := k
		switch {
		case containsSecretKey(lk):
			out[k] = Redacted
		default:
			out[k] = v
		}
	}
	return out
}

func containsSecretKey(k string) bool {
	lk := strings.ToLower(k)
	switch lk {
	case "password", "token", "secret", "api_key", "authorization", "auth",
		"webhook_url", "smtp_password", "bot_token", "access_token",
		"url", "header", "headers", "body":
		return true
	default:
		// Heuristic: keys that look like credentials.
		if strings.Contains(lk, "token") || strings.Contains(lk, "secret") ||
			strings.Contains(lk, "password") || strings.Contains(lk, "api_key") {
			return true
		}
		return false
	}
}
