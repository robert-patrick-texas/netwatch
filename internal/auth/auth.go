package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"netwatch/internal/domain"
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
	tokenIDKey
	peerLocalKey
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
		return domain.APIToken{}, "", fmt.Errorf("name required")
	}
	switch role {
	case domain.RoleViewer, domain.RoleOperator, domain.RoleAdmin:
	default:
		return domain.APIToken{}, "", fmt.Errorf("invalid role")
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
// With no Store, only a same-user Unix socket peer gets in.
func (a *Auther) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if PublicPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		role, tokenID, ok := a.authenticate(r)
		if !ok {
			// Same-UID Unix socket peer is always local admin (no default passwords).
			if HasPeerCred(r.Context()) {
				ctx := context.WithValue(r.Context(), roleKey, domain.RoleAdmin)
				ctx = context.WithValue(ctx, peerLocalKey, true)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			// Loopback HTTP: allow full access only if no active tokens (bootstrap).
			if a.allowLoopbackTrust(r) {
				ctx := context.WithValue(r.Context(), roleKey, domain.RoleAdmin)
				ctx = context.WithValue(ctx, peerLocalKey, true)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="netwatch"`)
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), roleKey, role)
		ctx = context.WithValue(ctx, tokenIDKey, tokenID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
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

func (a *Auther) authenticate(r *http.Request) (domain.Role, string, bool) {
	if a.Store == nil {
		return "", "", false
	}
	h := r.Header.Get("Authorization")
	if h == "" && r.URL.Path == eventsPath {
		if t := r.URL.Query().Get("token"); t != "" {
			h = "Bearer " + t
		}
	}
	if !strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return "", "", false
	}
	secret := strings.TrimSpace(h[7:])
	if secret == "" {
		return "", "", false
	}
	tok, err := a.Store.GetTokenByHash(r.Context(), HashSecret(secret))
	if err != nil || tok.RevokedAt != nil {
		return "", "", false
	}
	_ = a.Store.TouchToken(r.Context(), tok.ID, time.Now().UTC())
	return tok.Role, tok.ID, true
}

func (a *Auther) allowLoopbackTrust(r *http.Request) bool {
	if a.RequireAuth || a.Store == nil {
		return false
	}
	// A request that came through a proxy is not a local user, even when the
	// proxy runs on this host.
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" ||
		r.Header.Get("X-Real-Ip") != "" {
		return false
	}
	// The Host header must name loopback too. This stops DNS rebinding: a web
	// page whose own name resolves to 127.0.0.1 still sends its own name.
	if !loopbackHost(r.Host) {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	// If any token exists, require auth even on loopback (except unix peer path sets peerLocal).
	tokens, err := a.Store.ListTokens(r.Context())
	if err != nil {
		return false
	}
	for _, t := range tokens {
		if t.RevokedAt == nil {
			return false
		}
	}
	return true // bootstrap: no active tokens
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

// Require returns false and writes 403 if role lacks capability.
func Require(w http.ResponseWriter, r *http.Request, need func(domain.Role) bool) bool {
	role := RoleFrom(r.Context())
	if !need(role) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return false
	}
	return true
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
