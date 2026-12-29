package api

import (
	"io"
	"net/http"

	"netwatch/internal/auth"
	"netwatch/internal/config"
	"netwatch/internal/domain"
)

// maxImport caps an import document.
const maxImport = 2 << 20

// me tells a client its role, so the web UI shows only what the user may do.
func (s *Server) me(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, http.StatusOK, map[string]domain.Role{"role": auth.RoleFrom(r.Context())})
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) error {
	tokens, err := s.Svc.ListTokens(r.Context())
	return reply(w, tokens, err)
}

func (s *Server) addToken(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Name string      `json:"name"`
		Role domain.Role `json:"role"`
	}
	if err := decodeBody(w, r, &body); err != nil {
		return err
	}
	if body.Role == "" {
		body.Role = domain.RoleOperator
	}
	tok, secret, err := s.Svc.CreateToken(r.Context(), body.Name, body.Role)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "secret": secret})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) error {
	return done(w, s.Svc.RevokeToken(r.Context(), r.PathValue("id")))
}

func (s *Server) listNotifyChannels(w http.ResponseWriter, r *http.Request) error {
	chs, err := s.Svc.ListNotifyChannels(r.Context())
	return reply(w, chs, err)
}

// putNotifyChannel adds a channel, or updates the one with the given ID.
func (s *Server) putNotifyChannel(w http.ResponseWriter, r *http.Request) error {
	var ch domain.NotifyChannel
	if err := decodeBody(w, r, &ch); err != nil {
		return err
	}
	if _, err := s.Notifiers.Get(ch.Type); err != nil {
		return domain.Invalidf("%v", err)
	}
	ch.Enabled = true
	out, err := s.Svc.UpsertNotifyChannel(r.Context(), ch)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, out)
}

func (s *Server) listStatusPages(w http.ResponseWriter, r *http.Request) error {
	pages, err := s.Svc.ListStatusPages(r.Context())
	return reply(w, pages, err)
}

// putStatusPage adds a page, or updates the one with the given ID.
func (s *Server) putStatusPage(w http.ResponseWriter, r *http.Request) error {
	var sp domain.StatusPage
	if err := decodeBody(w, r, &sp); err != nil {
		return err
	}
	out, err := s.Svc.UpsertStatusPage(r.Context(), sp)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, out)
}

func (s *Server) deleteStatusPage(w http.ResponseWriter, r *http.Request) error {
	return done(w, s.Svc.DeleteStatusPage(r.Context(), r.PathValue("id")))
}

func (s *Server) importConfig(w http.ResponseWriter, r *http.Request) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImport))
	if err != nil {
		return domain.Invalidf("%v", err)
	}
	doc, err := config.ParseImport(raw)
	if err != nil {
		return domain.Invalidf("%v", err)
	}
	if r.URL.Query().Get("preview") == "1" {
		doc.Preview = true
	}
	results, err := s.Svc.ImportConfig(r.Context(), doc)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{
		"preview": doc.Preview,
		"doc":     config.RedactDoc(doc),
		"results": results,
	})
}
