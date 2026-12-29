package api

import (
	"net/http"
	"testing"
	"time"
)

var LimitBody = limitBody

// SetBodyTimeout changes the limit of a request body for one test.
func SetBodyTimeout(t *testing.T, d time.Duration) {
	old := bodyTimeout
	bodyTimeout = d
	t.Cleanup(func() { bodyTimeout = old })
}

// Patterns lists the ServeMux pattern of each route, for the tests that must
// cover every one.
func (s *Server) Patterns() []string {
	var out []string
	for _, rt := range s.routes() {
		out = append(out, rt.pattern)
	}
	return out
}

func (s *Server) WriteError(w http.ResponseWriter, err error) { s.writeError(w, err) }
