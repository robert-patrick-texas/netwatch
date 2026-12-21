package tui

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"netwatch/internal/app"
)

func TestWithSocketFetchesOverUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "nw.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]app.StatusRow{{MonitorID: "m1", Name: "web"}})
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	m := New("http://192.0.2.1:9").withSocket(sock)
	msg, ok := m.fetch()().(dataMsg)
	if !ok || msg.err != nil || len(msg.rows) != 1 || msg.rows[0].Name != "web" {
		t.Fatalf("fetch over the socket: %+v", msg)
	}
}
