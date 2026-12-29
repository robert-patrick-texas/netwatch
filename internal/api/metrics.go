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
	fmt.Fprintf(w, "# HELP netwatch_info Build info.\n# TYPE netwatch_info gauge\n")
	fmt.Fprintf(w, "netwatch_info{version=%q} 1\n", buildinfo.Version)
	fmt.Fprintf(w, "# HELP netwatch_database_down The last read or write of the database failed.\n# TYPE netwatch_database_down gauge\n")
	fmt.Fprintf(w, "netwatch_database_down %s\n", bool01(h["database_down"]))
	fmt.Fprintf(w, "# HELP netwatch_spool_size_bytes Spool file size.\n# TYPE netwatch_spool_size_bytes gauge\n")
	fmt.Fprintf(w, "netwatch_spool_size_bytes %v\n", h["spool_size"])
	fmt.Fprintf(w, "# HELP netwatch_spool_full Spool at capacity.\n# TYPE netwatch_spool_full gauge\n")
	fmt.Fprintf(w, "netwatch_spool_full %s\n", bool01(h["spool_full"]))
	fmt.Fprintf(w, "# HELP netwatch_spool_degraded Spool degraded/gap.\n# TYPE netwatch_spool_degraded gauge\n")
	fmt.Fprintf(w, "netwatch_spool_degraded %s\n", bool01(h["spool_degraded"]))
	fmt.Fprintf(w, "# HELP netwatch_spool_waiting Results that wait for the database.\n# TYPE netwatch_spool_waiting gauge\n")
	fmt.Fprintf(w, "netwatch_spool_waiting %v\n", h["spool_waiting"])
	fmt.Fprintf(w, "# HELP netwatch_spool_rejected_total Results set aside because the database refuses them.\n# TYPE netwatch_spool_rejected_total counter\n")
	fmt.Fprintf(w, "netwatch_spool_rejected_total %v\n", h["spool_rejected"])
	fmt.Fprintf(w, "# HELP netwatch_unclean_start The run before this one ended without a clean stop.\n# TYPE netwatch_unclean_start gauge\n")
	fmt.Fprintf(w, "netwatch_unclean_start %s\n", bool01(h["unclean_start"]))
	fmt.Fprintf(w, "# HELP netwatch_probe_starts_total Probe starts since process boot.\n# TYPE netwatch_probe_starts_total counter\n")
	fmt.Fprintf(w, "netwatch_probe_starts_total %v\n", h["probe_starts"])
	fmt.Fprintf(w, "# HELP netwatch_active_workers In-flight probes.\n# TYPE netwatch_active_workers gauge\n")
	fmt.Fprintf(w, "netwatch_active_workers %v\n", h["active_workers"])
	fmt.Fprintf(w, "# HELP netwatch_missed_work_total Scheduler missed work signals.\n# TYPE netwatch_missed_work_total counter\n")
	fmt.Fprintf(w, "netwatch_missed_work_total %v\n", h["missed_work"])
	lag, _ := h["schedule_lag_ns"].(int64)
	fmt.Fprintf(w, "# HELP netwatch_schedule_lag_seconds Longest time a check had been due, in the last pass with a due check.\n# TYPE netwatch_schedule_lag_seconds gauge\n")
	fmt.Fprintf(w, "netwatch_schedule_lag_seconds %v\n", time.Duration(lag).Seconds())
	fmt.Fprintf(w, "# HELP netwatch_group_problems Bad groups that the scheduler works around.\n# TYPE netwatch_group_problems gauge\n")
	fmt.Fprintf(w, "netwatch_group_problems %v\n", h["group_problems"])
	fmt.Fprintf(w, "# HELP netwatch_go_sys_bytes Go MemStats.Sys.\n# TYPE netwatch_go_sys_bytes gauge\n")
	fmt.Fprintf(w, "netwatch_go_sys_bytes %d\n", ms.Sys)
	fmt.Fprintf(w, "# HELP go_goroutines Number of goroutines.\n# TYPE go_goroutines gauge\n")
	fmt.Fprintf(w, "go_goroutines %d\n", runtime.NumGoroutine())
	return nil
}

func bool01(v any) string {
	if b, ok := v.(bool); ok && b {
		return "1"
	}
	return "0"
}
