package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/config"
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
}

func New(svc *app.Service) *Server {
	s := &Server{Svc: svc, Mux: http.NewServeMux(), SSEInterval: 2 * time.Second}
	s.Auth = svc.Auther()
	s.Notifiers = notify.NewRegistry(
		notify.NewWebhook(), notify.NewNtfy(), notify.NewSMTP(),
		notify.NewSlack(), notify.NewDiscord(), notify.NewTelegram(),
	)
	s.routes()
	return s
}

func (s *Server) routes() {
	s.Mux.HandleFunc("/api/v1/health", s.handleHealth)
	s.Mux.HandleFunc("/api/v1/ready", s.handleReady)
	s.Mux.HandleFunc("/metrics", s.handleMetrics)
	s.Mux.HandleFunc("/api/v1/metrics", s.handleMetrics)
	s.Mux.HandleFunc("/api/v1/status", s.handleStatus)
	s.Mux.HandleFunc("/api/v1/events", s.handleSSE)
	s.Mux.HandleFunc("/api/v1/monitors", s.handleMonitors)
	s.Mux.HandleFunc("/api/v1/monitors/", s.handleMonitorSub)
	s.Mux.HandleFunc("/api/v1/groups", s.handleGroups)
	s.Mux.HandleFunc("/api/v1/tokens", s.handleTokens)
	s.Mux.HandleFunc("/api/v1/tokens/", s.handleTokenSub)
	s.Mux.HandleFunc("/api/v1/notify/channels", s.handleNotifyChannels)
	s.Mux.HandleFunc("/api/v1/status-pages", s.handleStatusPages)
	s.Mux.HandleFunc("/api/v1/status-pages/", s.handleStatusPageSub)
	s.Mux.HandleFunc("/api/v1/public/status/", s.handlePublicStatus)
	s.Mux.HandleFunc("/api/v1/import", s.handleImport)
	s.Mux.HandleFunc("/status/", s.handlePublicStatusHTML)
	static, err := fs.Sub(web.Assets, "static")
	if err == nil {
		s.Mux.Handle("/", http.FileServer(http.FS(static)))
	}
}

// Handler returns the mux behind auth and security headers. With no
// Auther (a store without token support), it fails closed: only public paths
// and a same-user Unix socket peer get in.
func (s *Server) Handler() http.Handler {
	a := s.Auth
	if a == nil {
		a = &auth.Auther{}
	}
	return securityHeaders(a.Middleware(s.Mux))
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

// maxBody caps a JSON request body.
const maxBody = 1 << 20

func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v)
}

func sameOriginWrite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site == "" || site == "same-origin" || site == "none" {
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	b, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"encode failed"}`))
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
	_, _ = w.Write([]byte("\n"))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Svc.Health(r.Context()))
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	rows, err := s.Svc.ListStatus(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, rows)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
		http.Error(w, `{"error":"forbidden"}`, 403)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "stream unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	send := func(event string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}
	rows, err := s.Svc.ListStatus(r.Context())
	if err != nil {
		send("error", map[string]string{"error": err.Error()})
		return
	}
	send("snapshot", map[string]any{"at": time.Now().UTC(), "rows": rows})
	iv := s.SSEInterval
	if iv <= 0 {
		iv = 2 * time.Second
	}
	ticker := time.NewTicker(iv)
	defer ticker.Stop()
	listErrStaleAfter := 10 * time.Second
	lastGood := time.Now()
	staleSent := false
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			rows, err := s.Svc.ListStatus(r.Context())
			if err != nil {
				if !staleSent && time.Since(lastGood) > listErrStaleAfter {
					send("stale", map[string]any{"since": lastGood.UTC(), "reason": "status_error"})
					staleSent = true
				}
				send("error", map[string]string{"error": err.Error()})
				continue
			}
			// Collector stall: every active observed monitor is older than
			// interval*DefaultStaleMult (never-observed monitors do not count).
			if collectorStale(rows, time.Now().UTC()) {
				if !staleSent {
					send("stale", map[string]any{"since": lastGood.UTC(), "reason": "collector_stall"})
					staleSent = true
				}
			} else {
				staleSent = false
				lastGood = time.Now()
			}
			send("update", map[string]any{"at": time.Now().UTC(), "rows": rows, "stale": staleSent})
		}
	}
}

// collectorStale reports a fleet-wide collector stall: at least one active
// monitor has been observed, and none of those observations are fresh relative
// to that monitor's own interval (interval * DefaultStaleMult).
func collectorStale(rows []app.StatusRow, now time.Time) bool {
	if len(rows) == 0 {
		return false
	}
	observed := 0
	for _, r := range rows {
		if r.Paused || r.Maintenance {
			continue
		}
		if r.LastAt.IsZero() {
			continue
		}
		observed++
		iv := r.Interval
		if iv <= 0 {
			iv = domain.DefaultInterval
		}
		after := iv * time.Duration(domain.DefaultStaleMult)
		if now.Sub(r.LastAt) <= after {
			return false
		}
	}
	return observed > 0
}

func (s *Server) handleMonitors(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleStatus(w, r)
	case http.MethodPost:
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanWrite() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
		var req app.AddMonitorRequest
		if err := decodeBody(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		m, err := s.Svc.AddMonitor(r.Context(), req)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		// Redact secrets in response params
		m.Params = domain.RedactSecrets(m.Params)
		writeJSON(w, 201, m)
	default:
		w.WriteHeader(405)
	}
}

func (s *Server) handleMonitorSub(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/monitors/")
	parts := strings.Split(path, "/")
	if len(parts) == 0 || parts[0] == "" {
		w.WriteHeader(404)
		return
	}
	id := domain.MonitorID(parts[0])
	if len(parts) == 1 && r.Method == http.MethodGet {
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		limit := 50
		if v := r.URL.Query().Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 1000 {
				writeJSON(w, 400, map[string]string{"error": "limit must be a whole number from 1 to 1000"})
				return
			}
			limit = n
		}
		if _, err := s.Svc.Store.GetMonitor(r.Context(), id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, 404, map[string]string{"error": "monitor not found"})
				return
			}
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		obs, err := s.Svc.History(r.Context(), id, limit)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		if obs == nil {
			obs = []domain.Observation{}
		}
		writeJSON(w, 200, obs)
		return
	}
	if len(parts) < 2 {
		w.WriteHeader(404)
		return
	}
	if parts[1] == "availability" || parts[1] == "buckets" || parts[1] == "incidents" {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
	} else {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanWrite() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
	}
	switch parts[1] {
	case "pause":
		writeErr(w, s.Svc.Pause(r.Context(), id))
	case "resume":
		writeErr(w, s.Svc.Resume(r.Context(), id))
	case "check":
		obs, err := s.Svc.CheckNow(r.Context(), id)
		if err != nil {
			status := 500
			if strings.Contains(err.Error(), "already running") {
				status = 409
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, obs)
	case "maintenance":
		if r.URL.Query().Get("clear") == "1" {
			writeErr(w, s.Svc.ClearMaintenance(r.Context(), id))
			return
		}
		until := 1 * time.Hour
		if v := r.URL.Query().Get("duration"); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				writeJSON(w, 400, map[string]string{"error": "duration must be a positive Go duration, such as 30m"})
				return
			}
			until = d
		}
		writeErr(w, s.Svc.SetMaintenance(r.Context(), id, until))
	case "availability":
		from, to := parseWindow(r, 24*time.Hour)
		rep, err := s.Svc.Availability(r.Context(), id, from, to)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, rep)
	case "buckets":
		kind := domain.BucketKind(r.URL.Query().Get("kind"))
		if kind == "" {
			kind = domain.Bucket1m
		}
		from, to := parseWindow(r, 2*time.Hour)
		buckets, err := s.Svc.Buckets(r.Context(), id, kind, from, to)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, buckets)
	case "incidents":
		incs, err := s.Svc.ListIncidents(r.Context(), id, 50)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, incs)
	default:
		w.WriteHeader(404)
	}
}

func parseWindow(r *http.Request, defSpan time.Duration) (time.Time, time.Time) {
	to := time.Now().UTC()
	from := to.Add(-defSpan)
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			to = t.UTC()
		}
	}
	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			from = t.UTC()
		}
	} else if v := r.URL.Query().Get("window"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			from = to.Add(-d)
		}
	}
	return from, to
}

func writeErr(w http.ResponseWriter, err error) {
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		groups, err := s.Svc.Store.ListGroups(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, groups)
		return
	}
	if role := auth.RoleFrom(r.Context()); role != "" && !role.CanWrite() {
		http.Error(w, `{"error":"forbidden"}`, 403)
		return
	}
	if !sameOriginWrite(r) {
		writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
		return
	}
	var body struct {
		Name     string         `json:"name"`
		ParentID domain.GroupID `json:"parent_id"`
		Interval string         `json:"interval"`
	}
	if err := decodeBody(w, r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var iv time.Duration
	if body.Interval != "" {
		var err error
		iv, err = time.ParseDuration(body.Interval)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	g, err := s.Svc.CreateGroup(r.Context(), body.Name, body.ParentID, iv)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 201, g)
}

func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	if role := auth.RoleFrom(r.Context()); !role.CanAdmin() {
		http.Error(w, `{"error":"forbidden"}`, 403)
		return
	}
	switch r.Method {
	case http.MethodGet:
		tokens, err := s.Svc.ListTokens(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, tokens)
	case http.MethodPost:
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
		var body struct {
			Name string      `json:"name"`
			Role domain.Role `json:"role"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if body.Role == "" {
			body.Role = domain.RoleOperator
		}
		tok, secret, err := s.Svc.CreateToken(r.Context(), body.Name, body.Role)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 201, map[string]any{"token": tok, "secret": secret})
	default:
		w.WriteHeader(405)
	}
}

func (s *Server) handleTokenSub(w http.ResponseWriter, r *http.Request) {
	if role := auth.RoleFrom(r.Context()); !role.CanAdmin() {
		http.Error(w, `{"error":"forbidden"}`, 403)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/tokens/")
	id = strings.TrimSuffix(id, "/revoke")
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/revoke") {
		w.WriteHeader(404)
		return
	}
	if !sameOriginWrite(r) {
		writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
		return
	}
	writeErr(w, s.Svc.RevokeToken(r.Context(), id))
}

func (s *Server) handleNotifyChannels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		chs, err := s.Svc.ListNotifyChannels(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, chs)
	case http.MethodPost:
		if role := auth.RoleFrom(r.Context()); !role.CanAdmin() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
		var ch domain.NotifyChannel
		if err := decodeBody(w, r, &ch); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if _, err := s.Notifiers.Get(ch.Type); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		ch.Enabled = true
		out, err := s.Svc.UpsertNotifyChannel(r.Context(), ch)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 201, out)
	default:
		w.WriteHeader(405)
	}
}

func (s *Server) handleStatusPages(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if role := auth.RoleFrom(r.Context()); role != "" && !role.CanRead() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		pages, err := s.Svc.ListStatusPages(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, pages)
	case http.MethodPost:
		if role := auth.RoleFrom(r.Context()); !role.CanAdmin() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
		var sp domain.StatusPage
		if err := decodeBody(w, r, &sp); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		out, err := s.Svc.UpsertStatusPage(r.Context(), sp)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 201, out)
	default:
		w.WriteHeader(405)
	}
}

func (s *Server) handleStatusPageSub(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/status-pages/"), "/")
	if id == "" {
		w.WriteHeader(404)
		return
	}
	if r.Method == http.MethodDelete {
		if role := auth.RoleFrom(r.Context()); !role.CanAdmin() {
			http.Error(w, `{"error":"forbidden"}`, 403)
			return
		}
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
		writeErr(w, s.Svc.DeleteStatusPage(r.Context(), id))
		return
	}
	w.WriteHeader(405)
}

func (s *Server) handlePublicStatus(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/api/v1/public/status/")
	slug = strings.Trim(slug, "/")
	page, err := s.Svc.PublicStatusPage(r.Context(), slug)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, 200, page)
}

func (s *Server) handlePublicStatusHTML(w http.ResponseWriter, r *http.Request) {
	slug := strings.Trim(strings.TrimPrefix(r.URL.Path, "/status/"), "/")
	page, err := s.Svc.PublicStatusPage(r.Context(), slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	title := html.EscapeString(page.Title)
	fmt.Fprintf(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>%s</title>
<style>body{font-family:system-ui;background:#0b1220;color:#e8eefc;margin:2rem}
h1{font-size:1.6rem} .m{padding:.5rem 0;border-bottom:1px solid #243047}
.ok{color:#3dd68c}.down{color:#ff6b6b}.deg{color:#ffd166}</style></head><body>
<h1>%s</h1>`, title, title)
	if page.Branding != "" {
		fmt.Fprintf(w, `<p>%s</p>`, html.EscapeString(page.Branding))
	}
	if page.IncidentNote != "" {
		fmt.Fprintf(w, `<p><em>%s</em></p>`, html.EscapeString(page.IncidentNote))
	}
	for _, m := range page.Monitors {
		cls := "ok"
		if m.State == domain.StateDown {
			cls = "down"
		} else if m.State == domain.StateDegraded {
			cls = "deg"
		}
		fmt.Fprintf(w, `<div class="m"><span class="%s">●</span> %s — %s</div>`,
			cls, html.EscapeString(m.Name), html.EscapeString(string(m.State)))
	}
	fmt.Fprint(w, `</body></html>`)
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	if role := auth.RoleFrom(r.Context()); !role.CanAdmin() {
		http.Error(w, `{"error":"forbidden"}`, 403)
		return
	}
	if !sameOriginWrite(r) {
		writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	doc, err := config.ParseImport(raw)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if r.URL.Query().Get("preview") == "1" {
		doc.Preview = true
	}
	results, err := s.Svc.ImportConfig(r.Context(), doc)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"preview": doc.Preview,
		"doc":     config.RedactDoc(doc),
		"results": results,
	})
}
