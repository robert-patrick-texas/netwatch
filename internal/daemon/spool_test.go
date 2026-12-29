package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/spool"
)

// TestRunRecordsWhatAKilledDaemonLeft starts on a spool with three failures
// that no daemon stored. They must open an incident with their own time.
func TestRunRecordsWhatAKilledDaemonLeft(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--data-dir", dir, "--http", "127.0.0.1:0"}
	a, _, stop := startDaemon(t, args...)
	c := unixClient(a.sock)
	resp, err := c.Post("http://netwatch.sock/api/v1/monitors", "application/json",
		strings.NewReader(`{"name":"web","type":"tcp","target":"192.0.2.1:9"}`))
	if err != nil {
		t.Fatal(err)
	}
	var m domain.Monitor
	err = json.NewDecoder(resp.Body).Decode(&m)
	resp.Body.Close()
	if err != nil || m.ID == "" {
		t.Fatalf("add: %+v %v", m, err)
	}
	if h := getOK(t, c, "http://netwatch.sock/api/v1/health"); h["unclean_start"] != false || h["spool_rejected"] != 0.0 {
		t.Fatalf("health of a new daemon: %v", h)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "spool", "running")); err != nil || len(b) == 0 {
		t.Fatalf("a kill of this daemon would not be seen: mark %q, %v", b, err)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d", code)
	}

	sp, err := spool.Open(filepath.Join(dir, "spool"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, unclean := sp.Unclean(); unclean {
		t.Fatal("the daemon stopped cleanly, and the spool says it did not")
	}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for i := range 3 {
		if err := sp.Accept(context.Background(), domain.Observation{ID: domain.ObservationID(domain.NewID()), MonitorID: m.ID, Outcome: domain.OutcomeFail, Sent: 1,
			FinishedAt: at.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := sp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spool", "running"), []byte("running\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	a, logs, stop := startDaemon(t, args...)
	c = unixClient(a.sock)
	var incs []domain.Incident
	for deadline := time.Now().Add(10 * time.Second); len(incs) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no incident: %s", logs)
		}
		resp, err := c.Get("http://netwatch.sock/api/v1/monitors/" + string(m.ID) + "/incidents")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err := json.Unmarshal(b, &incs); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
	}
	if !incs[0].OpenedAt.Equal(at.Add(2 * time.Minute)) {
		t.Fatalf("incident opened at %v, want the time of the third failure, %v", incs[0].OpenedAt, at.Add(2*time.Minute))
	}
	if h := getOK(t, c, "http://netwatch.sock/api/v1/health"); h["unclean_start"] != true {
		t.Fatalf("health after a kill: %v", h)
	}
	if !strings.Contains(logs.String(), "did not stop cleanly") {
		t.Fatalf("log: %s", logs)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

func TestSecondDaemonOnTheSameDataIsRefused(t *testing.T) {
	dir := t.TempDir()
	startDaemon(t, "--data-dir", dir, "--http", "127.0.0.1:0")
	var out syncBuffer
	args := []string{"--data-dir", dir, "--http", "127.0.0.1:0", "--sock", filepath.Join(dir, "other.sock")}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if code := run(ctx, args, &out); code != 1 || !strings.Contains(out.String(), "in use by another daemon") {
		t.Fatalf("exit %d, want 1: %s", code, out.String())
	}
}

// TestFailedStartKeepsTheUncleanMark kills a daemon. The next start finds its
// port in use and ends. The one after that must still report the kill.
func TestFailedStartKeepsTheUncleanMark(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "spool"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spool", "running"), []byte("running\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	var out syncBuffer
	if code := run(context.Background(), []string{"--data-dir", dir, "--http", busy.Addr().String()}, &out); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, out.String())
	}
	a, _, _ := startDaemon(t, "--data-dir", dir, "--http", "127.0.0.1:0")
	if h := getOK(t, unixClient(a.sock), "http://netwatch.sock/api/v1/health"); h["unclean_start"] != true {
		t.Fatalf("health: %v", h)
	}
}

// TestStopDuringANotice stops the daemon while a channel does not answer. The
// notice is the one about a kill, which a start sends.
func TestStopDuringANotice(t *testing.T) {
	asked, end := make(chan struct{}, 10), make(chan struct{})
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked <- struct{}{}; <-end }))
	defer hook.Close()
	defer close(end)
	dir := t.TempDir()
	args := []string{"--data-dir", dir, "--http", "127.0.0.1:0"}
	a, _, stop := startDaemon(t, args...)
	resp, err := unixClient(a.sock).Post("http://netwatch.sock/api/v1/notify/channels", "application/json",
		strings.NewReader(`{"name":"hook","type":"webhook","params":{"url":"`+hook.URL+`"}}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	stop()
	if err := os.WriteFile(filepath.Join(dir, "spool", "running"), []byte("running\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	old := minutely
	minutely = 10 * time.Millisecond
	_, logs, stop := startDaemon(t, args...)
	defer func() { minutely = old }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatalf("no notice: %s", logs)
	}
	began := time.Now()
	if code := stop(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if d := time.Since(began); d > 5*time.Second { // the notifier waits for 15 seconds
		t.Fatalf("the stop took %v", d)
	}
}
