package domain

import (
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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

// RedactSecrets hides the values of the secret keys, for API responses.
func RedactSecrets(params map[string]string) map[string]string {
	return redact(params, func(k, _ string) bool { return secretKey(k) })
}

// RedactChannel is RedactSecrets for a notification channel. Who knows an ntfy
// topic can read its notices and send false ones, and the URL of a server can
// hold a sign-in.
func RedactChannel(params map[string]string) map[string]string {
	return redact(params, func(k, v string) bool {
		return secretKey(k) || k == "topic" || (k == "server" && strings.Contains(v, "@"))
	})
}

func redact(params map[string]string, secret func(k, v string) bool) map[string]string {
	if params == nil {
		return nil
	}
	out := maps.Clone(params)
	for k, v := range params {
		if secret(k, v) {
			out[k] = Redacted
		}
	}
	return out
}

func secretKey(k string) bool {
	k = strings.ToLower(k)
	switch k {
	case "authorization", "auth", "webhook_url", "url", "header", "headers", "body", "community":
		return true
	}
	// Keys that look like credentials.
	return slices.ContainsFunc([]string{"token", "secret", "password", "api_key"}, func(part string) bool { return strings.Contains(k, part) })
}

// RedactTarget hides the sign-in of a target such as http://user:password@host/.
func RedactTarget(target string) string {
	start := 0
	if i := strings.Index(target, "://"); i >= 0 {
		start = i + len("://")
	}
	host := target[start:]
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	at := strings.LastIndexByte(host, '@')
	if at < 0 {
		return target
	}
	return target[:start] + Redacted + target[start+at:]
}

// CheckText refuses a name, a target or an ID that holds a control character or
// is not UTF-8. PostgreSQL takes no NUL, and a terminal obeys some of the others.
func CheckText(what, s string) error {
	if !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return Invalidf("the %s %q holds a control character", what, s)
	}
	return nil
}
