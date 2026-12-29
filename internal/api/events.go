package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
)

// events streams the status rows: a snapshot, then an update at each SSEInterval.
// It returns when the client leaves, when its token is revoked, or when
// EndStreams is called.
func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return errors.New("stream unsupported")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx holds events back without it
	send := func(event string, v any) {
		b, _ := encode(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}
	failing := false // the log says so once
	sendError := func(err error) {
		if !failing {
			s.Log.Error("live stream", "err", err)
		}
		failing = true
		_, text := answerFor(err)
		send("error", map[string]string{"error": text})
	}
	rows, err := s.Svc.RecentStatus(r.Context())
	if err != nil {
		sendError(err)
		return nil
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
			return nil
		case <-s.streams.Done():
			return nil
		case <-ticker.C:
			// A token can be revoked while its stream is open. When the store
			// cannot tell, the list below fails too, and says so.
			if role, err := s.Auth.Role(r); err == nil && !role.CanRead() {
				return nil
			}
			rows, err := s.Svc.RecentStatus(r.Context())
			if err != nil {
				if !staleSent && time.Since(lastGood) > listErrStaleAfter {
					send("stale", map[string]any{"since": lastGood.UTC(), "reason": "status_error"})
					staleSent = true
				}
				sendError(err)
				continue
			}
			failing = false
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
