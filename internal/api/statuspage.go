package api

import (
	"bytes"
	_ "embed"
	"errors"
	"html/template"
	"net/http"

	"netwatch/internal/domain"
	"netwatch/internal/store"
)

//go:embed statuspage.html
var statusPageHTML string

var statusPageTmpl = template.Must(template.New("statuspage").Parse(statusPageHTML))

// publicPage returns the page that the path names. Anyone may ask for it, so an
// error says no more than that the page is missing or not available.
func (s *Server) publicPage(r *http.Request) (domain.StatusPagePublic, error) {
	page, err := s.Svc.PublicStatusPage(r.Context(), r.PathValue("slug"))
	if store.IsNotFound(err) {
		err = store.ErrNotFound
	} else if err != nil {
		err = statusError{errors.New("the status page is not available"), http.StatusInternalServerError}
	}
	return page, err
}

func (s *Server) publicStatus(w http.ResponseWriter, r *http.Request) error {
	page, err := s.publicPage(r)
	return reply(w, page, err)
}

func (s *Server) publicStatusHTML(w http.ResponseWriter, r *http.Request) error {
	page, err := s.publicPage(r)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := statusPageTmpl.Execute(&b, page); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b.Bytes())
	return nil
}
