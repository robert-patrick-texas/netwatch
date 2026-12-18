package api

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
	"netwatch/internal/web"
)

// Server is the versioned REST + static UI surface.
type Server struct {
	Svc *app.Service
	Mux *http.ServeMux
}

func New(svc *app.Service) *Server {
	s := &Server{Svc: svc, Mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.Mux.HandleFunc("/api/v1/health", s.handleHealth)
	s.Mux.HandleFunc("/api/v1/status", s.handleStatus)
	s.Mux.HandleFunc("/api/v1/monitors", s.handleMonitors)
	s.Mux.HandleFunc("/api/v1/monitors/", s.handleMonitorSub)
	s.Mux.HandleFunc("/api/v1/groups", s.handleGroups)
	static, err := fs.Sub(web.Assets, "static")
	if err == nil {
		s.Mux.Handle("/", http.FileServer(http.FS(static)))
	}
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
	rows, err := s.Svc.ListStatus(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, rows)
}

func (s *Server) handleMonitors(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		rows, err := s.Svc.ListStatus(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, rows)
	case http.MethodPost:
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
		var req app.AddMonitorRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		m, err := s.Svc.AddMonitor(r.Context(), req)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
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
		obs, err := s.Svc.History(r.Context(), id, 50)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, obs)
		return
	}
	if len(parts) < 2 {
		w.WriteHeader(404)
		return
	}
	// Read endpoints (availability / buckets) allow GET.
	if parts[1] == "availability" || parts[1] == "buckets" {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
	} else {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		if !sameOriginWrite(r) {
			writeJSON(w, 403, map[string]string{"error": "cross-site writes refused"})
			return
		}
	}
	switch parts[1] {
	case "pause":
		err := s.Svc.Pause(r.Context(), id)
		writeErr(w, err)
	case "resume":
		err := s.Svc.Resume(r.Context(), id)
		writeErr(w, err)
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
		until := 1 * time.Hour
		if v := r.URL.Query().Get("duration"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				until = d
			}
		}
		if r.URL.Query().Get("clear") == "1" {
			writeErr(w, s.Svc.ClearMaintenance(r.Context(), id))
			return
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
		groups, err := s.Svc.Store.ListGroups(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, groups)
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
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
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

func (s *Server) Handler() http.Handler { return s.Mux }
