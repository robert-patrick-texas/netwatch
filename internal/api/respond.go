package api

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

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

// badRequest marks err as the client's mistake.
func badRequest(err error) error { return statusError{err, http.StatusBadRequest} }

// writeError sends err as JSON. A missing row is a 404, even inside a badRequest.
// An error that no rule names is a 500.
func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var se statusError
	switch {
	case store.IsNotFound(err):
		code = http.StatusNotFound
	case errors.As(err, &se):
		code = se.code
	}
	_ = writeJSON(w, code, map[string]string{"error": err.Error()})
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		return badRequest(err)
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
		return 0, badRequest(fmt.Errorf("%s must be a positive Go duration, such as 30m", name))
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
		return t, badRequest(fmt.Errorf("%s must be an RFC 3339 time, such as 2026-01-02T15:04:05Z", name))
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
		return from, to, badRequest(errors.New("from must be before to"))
	}
	return from, to, nil
}
