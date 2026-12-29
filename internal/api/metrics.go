package api

import (
	"fmt"
	"net/http"
	"runtime"
	"time"

	"netwatch/internal/buildinfo"
)

func (s *Server) health(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, 200, s.Svc.Health(r.Context()))
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) error {
	h := s.Svc.Health(r.Context())
	full, _ := h["spool_full"].(bool)
	down, _ := h["database_down"].(bool)
	ready := !full && !down
	status := 200
	if !ready {
		status = 503
	}
	return writeJSON(w, status, map[string]any{
		"ready":          ready,
		"ok":             ready,
		"database_down":  down,
		"spool_full":     full,
		"spool_degraded": h["spool_degraded"],
		"version":        buildinfo.Version,
	})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) error {
	h := s.Svc.Health(r.Context())
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, "# HELP netwatch_info Build info.\n# TYPE netwatch_info gauge\nnetwatch_info{version=%q} 1\n", buildinfo.Version)
	lag, _ := h["schedule_lag_ns"].(int64)
	for _, m := range []struct {
		name, kind, help string
		value            any
	}{
		{"netwatch_database_down", "gauge", "The last read or write of the database failed.", bool01(h["database_down"])},
		{"netwatch_spool_size_bytes", "gauge", "Spool file size.", h["spool_size"]},
		{"netwatch_spool_full", "gauge", "Spool at capacity.", bool01(h["spool_full"])},
		{"netwatch_spool_degraded", "gauge", "Spool degraded/gap.", bool01(h["spool_degraded"])},
		{"netwatch_spool_waiting", "gauge", "Results that wait for the database.", h["spool_waiting"]},
		{"netwatch_spool_rejected_total", "counter", "Results set aside because the database refuses them.", h["spool_rejected"]},
		{"netwatch_unclean_start", "gauge", "The run before this one ended without a clean stop.", bool01(h["unclean_start"])},
		{"netwatch_probe_starts_total", "counter", "Probe starts since process boot.", h["probe_starts"]},
		{"netwatch_active_workers", "gauge", "In-flight probes.", h["active_workers"]},
		{"netwatch_missed_work_total", "counter", "Scheduler missed work signals.", h["missed_work"]},
		{"netwatch_schedule_lag_seconds", "gauge", "Longest time a check had been due, in the last pass with a due check.", time.Duration(lag).Seconds()},
		{"netwatch_group_problems", "gauge", "Bad groups that the scheduler works around.", h["group_problems"]},
		{"netwatch_go_sys_bytes", "gauge", "Go MemStats.Sys.", ms.Sys},
		{"go_goroutines", "gauge", "Number of goroutines.", runtime.NumGoroutine()},
	} {
		fmt.Fprintf(w, "# HELP %[1]s %[2]s\n# TYPE %[1]s %[3]s\n%[1]s %[4]v\n", m.name, m.help, m.kind, m.value)
	}
	return nil
}

func bool01(v any) int {
	if v == true {
		return 1
	}
	return 0
}
