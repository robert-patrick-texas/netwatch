package api

var (
	BadRequest = badRequest
	WriteError = writeError
)

// Patterns lists the ServeMux pattern of each route, for the tests that must
// cover every one.
func (s *Server) Patterns() []string {
	var out []string
	for _, rt := range s.routes() {
		out = append(out, rt.pattern)
	}
	return out
}
