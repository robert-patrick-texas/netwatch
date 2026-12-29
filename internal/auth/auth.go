package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/store"
)

// TokenStore persists and looks up API tokens.
type TokenStore interface {
	ListTokens(ctx context.Context) ([]domain.APIToken, error)
	PutToken(ctx context.Context, t domain.APIToken) error
	GetTokenByHash(ctx context.Context, hash string) (domain.APIToken, error)
	RevokeToken(ctx context.Context, id string) error
	TouchToken(ctx context.Context, id string, at time.Time) error
}

// Context keys.
type ctxKey int

const (
	roleKey ctxKey = iota
	peerCredOKKey
)

// WithPeerCred marks the request connection as same-UID Unix peer.
func WithPeerCred(ctx context.Context) context.Context {
	return context.WithValue(ctx, peerCredOKKey, true)
}

// HasPeerCred reports same-UID Unix peer on the connection.
func HasPeerCred(ctx context.Context) bool {
	v, _ := ctx.Value(peerCredOKKey).(bool)
	return v
}

// Auther validates Bearer tokens and local peer-cred bootstrap.
type Auther struct {
	Store TokenStore
	// RequireAuth forces tokens even on loopback HTTP (Unix peer still local-admin).
	RequireAuth bool
	mu          sync.Mutex
}

// HashSecret returns sha256 hex of the raw secret.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// NewSecret creates a nw_ prefixed token secret.
func NewSecret() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "nw_" + hex.EncodeToString(b[:]), nil
}

// CreateToken mints a new token; returns the plaintext secret once.
func (a *Auther) CreateToken(ctx context.Context, name string, role domain.Role) (domain.APIToken, string, error) {
	if name == "" {
		return domain.APIToken{}, "", domain.Invalidf("name required")
	}
	if err := domain.CheckText("name", name); err != nil {
		return domain.APIToken{}, "", err
	}
	switch role {
	case domain.RoleViewer, domain.RoleOperator, domain.RoleAdmin:
	default:
		return domain.APIToken{}, "", domain.Invalidf("invalid role %q: use viewer, operator or admin", role)
	}
	secret, err := NewSecret()
	if err != nil {
		return domain.APIToken{}, "", err
	}
	t := domain.APIToken{
		ID:        string(domain.NewID()),
		Name:      name,
		Role:      role,
		Hash:      HashSecret(secret),
		CreatedAt: time.Now().UTC(),
	}
	if err := a.Store.PutToken(ctx, t); err != nil {
		return domain.APIToken{}, "", err
	}
	t.Hash = ""
	return t, secret, nil
}

// Middleware enforces auth for /api/ except the public paths (see PublicPath).
func (a *Auther) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if PublicPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		role, err := a.Role(r)
		if role == "" {
			refuse(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), roleKey, role)))
	})
}

// Role returns the role of the caller now, or "" when it has none. An error
// means that the store could not tell. With no Store, only a same-user Unix
// socket peer has a role.
func (a *Auther) Role(r *http.Request) (domain.Role, error) {
	role, err := a.tokenRole(r)
	switch {
	case role != "":
		return role, nil
	case HasPeerCred(r.Context()):
		// Same-UID Unix socket peer is always local admin (no default passwords).
		return domain.RoleAdmin, nil
	case err != nil:
		return "", err
	}
	// Loopback HTTP: allow full access only if no active tokens (bootstrap).
	if local, err := a.allowLoopbackTrust(r); !local {
		return "", err
	}
	return domain.RoleAdmin, nil
}

// refuse answers a request that has no role: 401, or 500 when err says that the
// tokens could not be read. The caller is unknown, so the answer gives no cause.
func refuse(w http.ResponseWriter, err error) {
	code, body := http.StatusUnauthorized, `{"error":"unauthorized"}`
	if err != nil {
		code, body = http.StatusInternalServerError, `{"error":"the daemon cannot read its tokens"}`
	} else {
		w.Header().Set("WWW-Authenticate", `Bearer realm="netwatch"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body + "\n"))
}

// PublicPath reports whether path needs no token: public status pages,
// health, readiness, metrics, and the static web UI (everything outside /api/).
func PublicPath(path string) bool {
	if strings.HasPrefix(path, "/api/v1/public/") || strings.HasPrefix(path, "/status/") ||
		path == "/api/v1/health" || path == "/api/v1/ready" ||
		path == "/metrics" || path == "/api/v1/metrics" {
		return true
	}
	return path == "/" || !strings.HasPrefix(path, "/api/")
}

// eventsPath is the one route that takes ?token=, because a browser
// EventSource cannot set an Authorization header.
const eventsPath = "/api/v1/events"

// touchEvery limits how often a token's last use is written: the web UI makes a
// request every few seconds, and each write is a sync of the disk.
const touchEvery = time.Minute

// tokenRole returns the role of the request's token. It is empty when the token
// is missing, unknown or revoked. An error means that the store could not tell.
func (a *Auther) tokenRole(r *http.Request) (domain.Role, error) {
	if a.Store == nil {
		return "", nil
	}
	h := r.Header.Get("Authorization")
	if h == "" && r.URL.Path == eventsPath {
		if t := r.URL.Query().Get("token"); t != "" {
			h = "Bearer " + t
		}
	}
	if !strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return "", nil
	}
	secret := strings.TrimSpace(h[7:])
	if secret == "" {
		return "", nil
	}
	tok, err := a.Store.GetTokenByHash(r.Context(), HashSecret(secret))
	switch {
	case store.IsNotFound(err), err == nil && tok.RevokedAt != nil:
		return "", nil
	case err != nil:
		return "", err
	}
	if now := time.Now().UTC(); tok.LastUsed == nil || now.Sub(*tok.LastUsed) >= touchEvery {
		_ = a.Store.TouchToken(r.Context(), tok.ID, now)
	}
	return tok.Role, nil
}

func (a *Auther) allowLoopbackTrust(r *http.Request) (bool, error) {
	if a.RequireAuth || a.Store == nil {
		return false, nil
	}
	// A request that came through a proxy is not a local user, even when the
	// proxy runs on this host.
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" ||
		r.Header.Get("X-Real-Ip") != "" {
		return false, nil
	}
	// The Host header must name loopback too. This stops DNS rebinding: a web
	// page whose own name resolves to 127.0.0.1 still sends its own name.
	if !loopbackHost(r.Host) {
		return false, nil
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false, nil
	}
	// If any token exists, require auth even on loopback.
	tokens, err := a.Store.ListTokens(r.Context())
	if err != nil {
		return false, err
	}
	for _, t := range tokens {
		if t.RevokedAt == nil {
			return false, nil
		}
	}
	return true, nil // bootstrap: no active tokens
}

// loopbackHost reports whether a Host header names this machine by a
// loopback address or "localhost".
func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.Trim(hostport, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// RoleFrom returns the role on the request context.
func RoleFrom(ctx context.Context) domain.Role {
	if v, ok := ctx.Value(roleKey).(domain.Role); ok {
		return v
	}
	return ""
}

// IsLoopbackAddr reports whether addr is loopback (for bind warnings).
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ConstantTimeEqual helpers for tests.
func EqualHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
