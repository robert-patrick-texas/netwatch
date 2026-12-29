package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/config"
	"netwatch/internal/domain"
	"netwatch/internal/store"
)

func (s *Server) listStatus(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.Svc.ListStatus(r.Context())
	return reply(w, rows, err)
}

func (s *Server) addMonitor(w http.ResponseWriter, r *http.Request) error {
	var req app.AddMonitorRequest
	if err := decodeBody(w, r, &req); err != nil {
		return err
	}
	m, err := s.Svc.AddMonitor(r.Context(), req)
	if err != nil {
		return err
	}
	m.Params = domain.RedactSecrets(m.Params)
	return writeJSON(w, http.StatusCreated, m)
}

// monitorHandler is a handler for the monitor that the path names.
type monitorHandler func(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error

// onMonitor calls handle with the {id} of the path, or answers 404 when no
// monitor has it.
func (s *Server) onMonitor(handle monitorHandler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		id := domain.MonitorID(r.PathValue("id"))
		_, err := s.Svc.Store.GetMonitor(r.Context(), id)
		if store.IsNotFound(err) {
			return fmt.Errorf("monitor %w", store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		return handle(w, r, id)
	}
}

func (s *Server) history(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		var err error
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 1000 {
			return badRequest(errors.New("limit must be a whole number from 1 to 1000"))
		}
	}
	obs, err := s.Svc.History(r.Context(), id, limit)
	return reply(w, obs, err)
}

func (s *Server) availability(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	from, to, err := queryWindow(r, 24*time.Hour)
	if err != nil {
		return err
	}
	rep, err := s.Svc.Availability(r.Context(), id, from, to)
	return reply(w, rep, err)
}

func (s *Server) buckets(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	kind := domain.BucketKind(r.URL.Query().Get("kind"))
	switch kind {
	case "":
		kind = domain.Bucket1m
	case domain.Bucket1m, domain.Bucket15m:
	default:
		return badRequest(fmt.Errorf("kind must be %s or %s", domain.Bucket1m, domain.Bucket15m))
	}
	from, to, err := queryWindow(r, 2*time.Hour)
	if err != nil {
		return err
	}
	buckets, err := s.Svc.Buckets(r.Context(), id, kind, from, to)
	return reply(w, buckets, err)
}

func (s *Server) incidents(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	incs, err := s.Svc.ListIncidents(r.Context(), id, 50)
	return reply(w, incs, err)
}

func (s *Server) check(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	obs, err := s.Svc.CheckNow(r.Context(), id)
	return reply(w, obs, err)
}

func (s *Server) config(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	c, err := s.Svc.MonitorConfig(r.Context(), id)
	return reply(w, c, err)
}

func (s *Server) editMonitor(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	var p app.MonitorPatch
	if err := decodePatch(w, r, &p); err != nil {
		return err
	}
	c, err := s.Svc.EditMonitor(r.Context(), id, p)
	return reply(w, c, err)
}

func (s *Server) deleteMonitor(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	return done(w, s.Svc.DeleteMonitor(r.Context(), id))
}

func (s *Server) pause(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	return done(w, s.Svc.Pause(r.Context(), id))
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	return done(w, s.Svc.Resume(r.Context(), id))
}

func (s *Server) maintenance(w http.ResponseWriter, r *http.Request, id domain.MonitorID) error {
	q := r.URL.Query()
	if q.Get("clear") == "1" {
		return done(w, s.Svc.ClearMaintenance(r.Context(), id))
	}
	d, err := queryDuration(q, "duration", time.Hour)
	if err != nil {
		return err
	}
	return done(w, s.Svc.SetMaintenance(r.Context(), id, d))
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) error {
	groups, err := s.Svc.Store.ListGroups(r.Context())
	return reply(w, groups, err)
}

func (s *Server) addGroup(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Name     string         `json:"name"`
		ParentID domain.GroupID `json:"parent_id"`
		Interval string         `json:"interval"`
		Tags     []string       `json:"tags"`
	}
	if err := decodeBody(w, r, &body); err != nil {
		return err
	}
	iv, err := config.ParseDuration(body.Interval)
	if err != nil {
		return err
	}
	g, err := s.Svc.CreateGroup(r.Context(), body.Name, body.ParentID, iv, body.Tags...)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, g)
}

func (s *Server) editGroup(w http.ResponseWriter, r *http.Request) error {
	var p app.GroupPatch
	if err := decodePatch(w, r, &p); err != nil {
		return err
	}
	g, err := s.Svc.EditGroup(r.Context(), domain.GroupID(r.PathValue("id")), p)
	return reply(w, g, err)
}

func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request) error {
	return done(w, s.Svc.DeleteGroup(r.Context(), domain.GroupID(r.PathValue("id"))))
}
