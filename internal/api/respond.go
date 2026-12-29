package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
	"netwatch/internal/schedule"
	"netwatch/internal/store"
)

// maxBody caps a JSON request body.
const maxBody = 1 << 20

// statusError is an error that names its HTTP status.
type statusError struct {
	error
	code int
}

func (e statusError) Unwrap() error { return e.error }

// failed is the answer for an error that no rule names. Its cause can name the
// database, its user and its address, so only the log has it.
const failed = "the daemon failed: its log says why"

// answerFor returns the HTTP status and the text that a client gets for err.
func answerFor(err error) (code int, text string) {
	var se statusError
	switch {
	case store.IsNotFound(err), errors.Is(err, store.ErrNoMonitor): // the second: deleted during its check
		code = http.StatusNotFound
	case errors.As(err, &se):
		code = se.code
	case errors.As(err, new(domain.InvalidError)):
		code = http.StatusBadRequest
	case errors.Is(err, store.ErrGroupInUse), errors.Is(err, app.ErrRootGroup), errors.Is(err, schedule.ErrRunning):
		code = http.StatusConflict
	case errors.Is(err, schedule.ErrWaits):
		code = http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError, failed
	}
	return code, err.Error()
}

// writeError sends err as JSON.
func (s *Server) writeError(w http.ResponseWriter, err error) {
	code, text := answerFor(err)
	if text == failed && !errors.Is(err, context.Canceled) { // that is a client that left
		s.Log.Error("request failed", "err", err)
	}
	_ = writeJSON(w, code, map[string]string{"error": text})
}

// encode is encoding/json, but an empty list is [] and never null.
func encode(v any) ([]byte, error) {
	return jsonv2.Marshal(v, json.DefaultOptionsV1(), jsonv2.FormatNilSliceAsNull(false))
}

func writeJSON(w http.ResponseWriter, code int, v any) error {
	b, err := encode(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
	return nil
}

// reply sends v with 200, or passes err on. It fits a service call that returns both.
func reply(w http.ResponseWriter, v any, err error) error {
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, v)
}

// done answers an operation that returns only an error.
func done(w http.ResponseWriter, err error) error {
	return reply(w, map[string]string{"ok": "true"}, err)
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	return badBody(bodyDecoder(w, r).Decode(v))
}

// decodePatch reads the settings to change. A field that it does not know is an
// error: a setting that is misspelled must not look like one that was changed.
func decodePatch(w http.ResponseWriter, r *http.Request, v any) error {
	dec := bodyDecoder(w, r)
	dec.DisallowUnknownFields()
	return badBody(dec.Decode(v))
}

func bodyDecoder(w http.ResponseWriter, r *http.Request) *json.Decoder {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
}

func badBody(err error) error {
	if err != nil {
		return domain.Invalidf("the request body: %v", err)
	}
	return nil
}

// queryDuration reads a positive duration from the query, or def when it is absent.
func queryDuration(q url.Values, name string, def time.Duration) (time.Duration, error) {
	v := q.Get(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, domain.Invalidf("%s must be a positive Go duration, such as 30m", name)
	}
	return d, nil
}

// queryTime reads an RFC 3339 time from the query, or def when it is absent.
func queryTime(q url.Values, name string, def time.Time) (time.Time, error) {
	v := q.Get(name)
	if v == "" {
		return def, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return t, domain.Invalidf("%s must be an RFC 3339 time, such as 2026-01-02T15:04:05Z", name)
	}
	return t.UTC(), nil
}

// queryWindow reads ?from=&to= or ?window=. from wins over window; to defaults to now.
func queryWindow(r *http.Request, def time.Duration) (from, to time.Time, err error) {
	q := r.URL.Query()
	span, err := queryDuration(q, "window", def)
	if err != nil {
		return from, to, err
	}
	if to, err = queryTime(q, "to", time.Now().UTC()); err != nil {
		return from, to, err
	}
	if from, err = queryTime(q, "from", to.Add(-span)); err != nil {
		return from, to, err
	}
	if !from.Before(to) {
		return from, to, domain.Invalidf("from must be before to")
	}
	if from.Year() < 0 || to.Year() > 9999 { // JSON has no such time
		return from, to, domain.Invalidf("from and to must be in the years 0 to 9999, in UTC")
	}
	return from, to, nil
}
