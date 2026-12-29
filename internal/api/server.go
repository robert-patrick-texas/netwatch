package api

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
	"netwatch/internal/web"
)

// Server is the versioned REST + static UI surface.
type Server struct {
	Svc       *app.Service
	Auth      *auth.Auther
	Notifiers *notify.Registry
	Mux       *http.ServeMux
	// SSEInterval is the time between SSE update events (default 2s).
	SSEInterval time.Duration
	// EndStreams ends every open SSE stream. Call it before the HTTP server's
	// Shutdown, which waits for each open request.
	EndStreams context.CancelFunc
	streams    context.Context
}

func New(svc *app.Service) *Server {
	s := &Server{Svc: svc, Mux: http.NewServeMux(), SSEInterval: 2 * time.Second}
	s.streams, s.EndStreams = context.WithCancel(context.Background())
	s.Auth = svc.Auther()
	s.Notifiers = notify.NewRegistry(
		notify.NewWebhook(), notify.NewNtfy(), notify.NewSMTP(),
		notify.NewSlack(), notify.NewDiscord(), notify.NewTelegram(),
	)
	s.mount()
	return s
}

// handler answers a request, or returns the error for guard to send.
type handler func(w http.ResponseWriter, r *http.Request) error

// route is one operation: its ServeMux pattern (always with a method), who may
// use it, and its handler.
type route struct {
	pattern string
	need    func(domain.Role) bool
	handle  handler
}

// routes is the whole API. auth.PublicPath must also name each public route.
func (s *Server) routes() []route {
	public := func(domain.Role) bool { return true }
	viewer, operator, admin := domain.Role.CanRead, domain.Role.CanWrite, domain.Role.CanAdmin
	return []route{
		{"GET /api/v1/health", public, s.health},
		{"GET /api/v1/ready", public, s.ready},
		{"GET /api/v1/metrics", public, s.metrics},
		{"GET /metrics", public, s.metrics},
		{"GET /api/v1/public/status/{slug...}", public, s.publicStatus},
		{"GET /status/{slug...}", public, s.publicStatusHTML},

		{"GET /api/v1/me", viewer, s.me},
		{"GET /api/v1/status", viewer, s.listStatus},
		{"GET /api/v1/events", viewer, s.events},

		{"GET /api/v1/monitors", viewer, s.listStatus},
		{"POST /api/v1/monitors", operator, s.addMonitor},
		{"GET /api/v1/monitors/{id}", viewer, s.onMonitor(s.history)},
		{"PATCH /api/v1/monitors/{id}", operator, s.onMonitor(s.editMonitor)},
		{"DELETE /api/v1/monitors/{id}", operator, s.onMonitor(s.deleteMonitor)},
		{"GET /api/v1/monitors/{id}/config", viewer, s.onMonitor(s.config)},
		{"GET /api/v1/monitors/{id}/availability", viewer, s.onMonitor(s.availability)},
		{"GET /api/v1/monitors/{id}/buckets", viewer, s.onMonitor(s.buckets)},
		{"GET /api/v1/monitors/{id}/incidents", viewer, s.onMonitor(s.incidents)},
		{"POST /api/v1/monitors/{id}/check", operator, s.onMonitor(s.check)},
		{"POST /api/v1/monitors/{id}/pause", operator, s.onMonitor(s.pause)},
		{"POST /api/v1/monitors/{id}/resume", operator, s.onMonitor(s.resume)},
		{"POST /api/v1/monitors/{id}/maintenance", operator, s.onMonitor(s.maintenance)},

		{"GET /api/v1/groups", viewer, s.listGroups},
		{"POST /api/v1/groups", operator, s.addGroup},
		{"PATCH /api/v1/groups/{id}", operator, s.editGroup},
		{"DELETE /api/v1/groups/{id}", operator, s.deleteGroup},

		{"GET /api/v1/tokens", admin, s.listTokens},
		{"POST /api/v1/tokens", admin, s.addToken},
		{"POST /api/v1/tokens/{id}/revoke", admin, s.revokeToken},
		{"GET /api/v1/notify/channels", viewer, s.listNotifyChannels},
		{"POST /api/v1/notify/channels", admin, s.putNotifyChannel},
		{"GET /api/v1/status-pages", viewer, s.listStatusPages},
		{"POST /api/v1/status-pages", admin, s.putStatusPage},
		{"DELETE /api/v1/status-pages/{id}", admin, s.deleteStatusPage},
		{"POST /api/v1/import", admin, s.importConfig},
	}
}

// mount registers the routes, then what answers when none of them fits.
func (s *Server) mount() {
	methods := map[string][]string{}
	for _, rt := range s.routes() {
		s.Mux.HandleFunc(rt.pattern, guard(rt.need, rt.handle))
		method, path, _ := strings.Cut(rt.pattern, " ")
		if method == http.MethodGet {
			method = "GET, HEAD" // a GET pattern serves HEAD too
		}
		methods[path] = append(methods[path], method)
	}
	// ServeMux sends its own 405 as text, and only when no other pattern fits.
	// "/" always fits, so each path needs a pattern for its wrong methods.
	for path, allowed := range methods {
		s.Mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			writeError(w, statusError{errors.New("method not allowed"), http.StatusMethodNotAllowed})
		})
	}
	s.Mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, statusError{errors.New("no such API path"), http.StatusNotFound})
	})
	static, err := fs.Sub(web.Assets, "static")
	if err == nil {
		s.Mux.Handle("/", http.FileServer(http.FS(static)))
	}
}

// guard is the one place that checks the role, refuses a write from another
// site, and sends a handler's error.
func guard(need func(domain.Role) bool, handle handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var err error
		switch {
		case !need(auth.RoleFrom(r.Context())):
			err = statusError{errors.New("forbidden"), http.StatusForbidden}
		case crossSiteWrite(r):
			err = statusError{errors.New("cross-site writes refused"), http.StatusForbidden}
		default:
			err = handle(w, r)
		}
		if err != nil {
			writeError(w, err)
		}
	}
}

// crossSiteWrite reports a write that a browser sent for a page of another site.
// Only browsers send Sec-Fetch-Site.
func crossSiteWrite(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site != "" && site != "same-origin" && site != "none"
}

// Handler returns the mux behind auth and security headers.
func (s *Server) Handler() http.Handler {
	return securityHeaders(s.Auth.Middleware(s.Mux))
}

// contentSecurityPolicy allows only this origin. Public status pages carry an
// inline <style>, so styles may be inline; scripts may not.
const contentSecurityPolicy = "default-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}
