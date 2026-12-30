package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"netwatch/internal/api"
	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/buildinfo"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/probe"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
)

// runCLI runs one command in-process and returns its exit code and output.
func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	stdout, stderr = &out, &errb
	defer func() { stdout, stderr = os.Stdout, os.Stderr }()
	code := Run(args)
	return code, out.String(), errb.String()
}

// clearEnv points the CLI at url and clears the other variables.
func clearEnv(t *testing.T, url string) {
	t.Setenv("NETWATCH_URL", url)
	t.Setenv("NETWATCH_SOCK", "")
	t.Setenv("NETWATCH_TOKEN", "")
}

// newDaemon serves the real API with a SQLite store under a temp dir.
func newDaemon(t *testing.T) (*httptest.Server, *app.Service) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "netwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sp, err := spool.Open(filepath.Join(dir, "spool"), &spool.Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sp.Close() })
	reg := probe.NewRegistry(probe.NewHTTPProbe(), probe.NewTCPProbe())
	sched := schedule.New(st, sp, reg, clock.NewReal(), 4, nil)
	svc := &app.Service{Store: st, Spool: sp, Scheduler: sched}
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.New(svc).Handler())
	t.Cleanup(srv.Close)
	return srv, svc
}

// fixture is an HTTP target that answers 200.
func fixture(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "fixture")
	}))
	t.Cleanup(s.Close)
	return s.URL + "/"
}

func statusRows(t *testing.T) []app.StatusRow {
	t.Helper()
	code, out, errs := runCLI(t, "status", "--json")
	if code != ExitOK {
		t.Fatalf("status --json: %d %s", code, errs)
	}
	var rows []app.StatusRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("status --json is not JSON: %v: %s", err, out)
	}
	return rows
}

func TestHelpAndVersion(t *testing.T) {
	clearEnv(t, "http://127.0.0.1:9")
	if code, _, errs := runCLI(t); code != ExitUsage || !strings.Contains(errs, "Usage:") {
		t.Fatalf("no args: %d %q", code, errs)
	}
	for _, h := range []string{"help", "-h", "--help"} {
		code, out, _ := runCLI(t, h)
		if code != ExitOK || !strings.Contains(out, "Usage:") || !strings.Contains(out, "NETWATCH_SOCK") {
			t.Fatalf("%s: %d %q", h, code, out)
		}
	}
	code, _, errs := runCLI(t, "frobnicate")
	if code != ExitUsage || !strings.Contains(errs, `unknown command "frobnicate"`) {
		t.Fatalf("unknown command: %d %q", code, errs)
	}
	code, out, _ := runCLI(t, "version")
	if code != ExitOK || out != buildinfo.Name+" "+buildinfo.Version+"\n" {
		t.Fatalf("version: %d %q", code, out)
	}
}

// TestCommandsAgainstDaemon runs each command against the real API.
func TestCommandsAgainstDaemon(t *testing.T) {
	srv, _ := newDaemon(t)
	clearEnv(t, srv.URL)
	target := fixture(t)

	if code, out, _ := runCLI(t, "status"); code != ExitOK || out != "no monitors\n" {
		t.Fatalf("empty status: %d %q", code, out)
	}
	if code, out, _ := runCLI(t, "health"); code != ExitOK || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("health: %d %q", code, out)
	}

	code, out, errs := runCLI(t, "add", "--name", "web", "--type", "http", "--target", target, "--interval", "1m")
	if code != ExitOK || !strings.Contains(out, "created monitor ") || !strings.Contains(out, "outcome=ok") {
		t.Fatalf("add: %d %q %q", code, out, errs)
	}
	rows := statusRows(t)
	if len(rows) != 1 || rows[0].Name != "web" || rows[0].State != "healthy" {
		t.Fatalf("rows after add: %+v", rows)
	}
	id := string(rows[0].MonitorID)

	code, out, _ = runCLI(t, "status")
	if code != ExitOK || !strings.Contains(out, id) || !strings.Contains(out, "healthy") || !strings.Contains(out, "collector=ok") {
		t.Fatalf("status table: %d %q", code, out)
	}

	code, out, _ = runCLI(t, "check", id)
	var obs domain.Observation
	if code != ExitOK || json.Unmarshal([]byte(out), &obs) != nil || obs.Outcome != "ok" {
		t.Fatalf("check: %d %q", code, out)
	}

	// --limit cuts the list; before the fix it was ignored.
	code, out, _ = runCLI(t, "history", id, "--limit", "1")
	var hist []map[string]any
	if code != ExitOK || json.Unmarshal([]byte(out), &hist) != nil || len(hist) != 1 {
		t.Fatalf("history --limit 1: %d %q", code, out)
	}
	code, out, _ = runCLI(t, "history", "--limit", "5", id)
	if code != ExitOK || json.Unmarshal([]byte(out), &hist) != nil || len(hist) != 2 {
		t.Fatalf("history: want 2 rows: %d %q", code, out)
	}
	code, out, _ = runCLI(t, "history", "--json=false", id)
	if code != ExitOK || strings.Count(out, "\n") != 2 || !strings.Contains(out, "ok ") {
		t.Fatalf("history table: %d %q", code, out)
	}

	if code, out, _ = runCLI(t, "avail", id, "--window", "1h"); code != ExitOK || !strings.Contains(out, "availability") {
		t.Fatalf("avail: %d %q", code, out)
	}
	if code, out, _ = runCLI(t, "buckets", id, "--kind", "1m", "--window", "1h"); code != ExitOK || !strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatalf("buckets: %d %q", code, out)
	}

	if code, _, _ = runCLI(t, "pause", id); code != ExitOK || !statusRows(t)[0].Paused {
		t.Fatal("pause did not pause")
	}
	if code, _, _ = runCLI(t, "resume", id); code != ExitOK || statusRows(t)[0].Paused {
		t.Fatal("resume did not resume")
	}
	if code, _, _ = runCLI(t, "maint", id, "--for", "5m"); code != ExitOK || !statusRows(t)[0].Maintenance {
		t.Fatal("maint --for did not set maintenance")
	}
	if code, _, _ = runCLI(t, "maint", "--clear", id); code != ExitOK || statusRows(t)[0].Maintenance {
		t.Fatal("maint --clear did not clear maintenance")
	}

	code, out, _ = runCLI(t, "status-page", "create", "--slug", "ops", "--title", "Ops", "--public", "--monitors", id)
	if code != ExitOK || !strings.Contains(out, `"ops"`) {
		t.Fatalf("status-page create: %d %q", code, out)
	}

	// The daemon answers 404 for an unknown id, and the CLI says so.
	if code, _, errs := runCLI(t, "history", "no-such-id"); code != ExitFailed || !strings.Contains(errs, "monitor not found") {
		t.Fatalf("history of an unknown id: %d %q", code, errs)
	}

	// A monitor that does not exist: the daemon answers 4xx or 5xx.
	if code, _, _ = runCLI(t, "check", "no-such-id"); code != ExitFailed {
		t.Fatalf("check unknown id: %d", code)
	}

	// The first token ends loopback bootstrap: later calls need it.
	code, out, _ = runCLI(t, "token", "create", "--name", "admin", "--role", "admin")
	var tok struct {
		Secret string `json:"secret"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &tok) != nil || tok.Secret == "" {
		t.Fatalf("token create: %d %q", code, out)
	}
	if code, _, errs = runCLI(t, "status"); code != ExitFailed || !strings.Contains(errs, "set NETWATCH_TOKEN") {
		t.Fatalf("status without a token after bootstrap: %d %q", code, errs)
	}
	if code, _, _ = runCLI(t, "history", id); code != ExitFailed {
		t.Fatalf("history without a token after bootstrap: %d", code)
	}
	t.Setenv("NETWATCH_TOKEN", tok.Secret)
	if rows := statusRows(t); len(rows) != 1 {
		t.Fatalf("status with NETWATCH_TOKEN: %+v", rows)
	}
}

func TestImportExampleFile(t *testing.T) {
	srv, _ := newDaemon(t)
	clearEnv(t, srv.URL)
	example := filepath.Join("..", "..", "examples", "monitors.example.yaml")

	type result struct {
		Preview bool `json:"preview"`
		Results []struct {
			Kind, Key, Action, Message string
		} `json:"results"`
	}
	run := func(args ...string) result {
		t.Helper()
		code, out, errs := runCLI(t, args...)
		if code != ExitOK {
			t.Fatalf("%v: %d %q %q", args, code, out, errs)
		}
		var r result
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return r
	}
	actions := func(r result) map[string]int {
		m := map[string]int{}
		for _, row := range r.Results {
			m[row.Action]++
		}
		return m
	}

	p := run("import", "--preview", "--json", example)
	if !p.Preview || actions(p)["create"] != 6 || len(p.Results) != 6 {
		t.Fatalf("preview: %+v", p)
	}
	if rows := statusRows(t); len(rows) != 0 {
		t.Fatalf("preview created monitors: %+v", rows)
	}
	first := run("import", "--json", example)
	if first.Preview || actions(first)["create"] != 6 {
		t.Fatalf("first import: %+v", first)
	}
	if rows := statusRows(t); len(rows) != 5 {
		t.Fatalf("want 5 monitors after import, got %d", len(rows))
	}
	second := run("import", example, "--json")
	if actions(second)["skip"] != 6 {
		t.Fatalf("second import should skip every row: %+v", second)
	}
	if rows := statusRows(t); len(rows) != 5 {
		t.Fatalf("second import changed the monitors: %d", len(rows))
	}

	// Without --json there is a line for each row, for a person to read.
	code, out, _ := runCLI(t, "import", "--preview", example)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != ExitOK || len(lines) != 7 || !strings.HasPrefix(lines[0], "skip    group    ") || !strings.HasSuffix(lines[0], "  exists") || !strings.Contains(lines[6], "nothing is changed") {
		t.Fatalf("import as text: %d\n%s", code, out)
	}
}

func TestImportFailures(t *testing.T) {
	srv, _ := newDaemon(t)
	clearEnv(t, srv.URL)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// A row the daemon rejects: the daemon answers 200, the CLI must not exit 0.
	bad := write("bad.yaml", "monitors:\n  - name: slow\n    type: tcp\n    target: 192.0.2.1:22\n    interval: 7s\n")
	code, out, errs := runCLI(t, "import", bad)
	if code != ExitFailed || !strings.Contains(out, "error   monitor  slow|tcp|192.0.2.1:22  invalid interval 7s") || !strings.Contains(errs, "1 of 1 rows failed") {
		t.Fatalf("import with a bad row: %d %q %q", code, out, errs)
	}
	// A document the daemon cannot parse.
	if code, _, _ = runCLI(t, "import", write("v2.yaml", "version: 2\n")); code != ExitFailed {
		t.Fatalf("version 2: %d", code)
	}
	if code, _, _ = runCLI(t, "import", filepath.Join(dir, "missing.yaml")); code != ExitFailed {
		t.Fatalf("missing file: %d", code)
	}
}

// recorder is a fake daemon that records requests and answers with a fixed reply.
type recorder struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []string
	reply  func(w http.ResponseWriter, r *http.Request)
}

func (rc *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	rc.reqs = append(rc.reqs, r)
	rc.bodies = append(rc.bodies, string(b))
	rc.mu.Unlock()
	if rc.reply != nil {
		rc.reply(w, r)
		return
	}
	_, _ = io.WriteString(w, "{}")
}

func (rc *recorder) count() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.reqs)
}

func (rc *recorder) last() (*http.Request, string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.reqs[len(rc.reqs)-1], rc.bodies[len(rc.bodies)-1]
}

func fakeDaemon(t *testing.T, reply func(w http.ResponseWriter, r *http.Request)) *recorder {
	t.Helper()
	rc := &recorder{reply: reply}
	s := httptest.NewServer(rc)
	t.Cleanup(s.Close)
	clearEnv(t, s.URL)
	return rc
}

func TestUsageErrorsSendNothing(t *testing.T) {
	rc := fakeDaemon(t, nil)
	f := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(f, []byte("monitors: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := [][]string{
		{"status", "--bogus"}, {"status", "extra"},
		{"add"}, {"add", "--name", "a"}, {"add", "--name", "a", "--target", "192.0.2.1", "--spread-n", "-1"},
		{"add", "--name", "a", "--target", "192.0.2.1", "--interval", "7s"},
		{"add", "--name", "a", "--target", "192.0.2.1", "stray"},
		{"add", "--name", "a", "--target", "192.0.2.1", "--param", "expect_status"},
		{"add", "--name", "a", "--target", "192.0.2.1", "--expect-status", "ok"},
		{"add", "--name", "a", "--target", "192.0.2.1", "--expect-status", "0"},
		{"add", "--name", "a", "--target", "192.0.2.1", "--timeout", "5"},
		{"show"}, {"show", "a", "b"}, {"edit"}, {"edit", "a"}, {"edit", "a", "b", "--name", "n"}, {"edit", "--name", "n"},
		{"edit", "a", "--type", "tcp"}, {"edit", "a", "--fail-threshold", "-1"}, {"edit", "a", "--interval", "7s"},
		{"delete"}, {"delete", "a", "b", "--yes"}, {"delete", "--yes"}, {"delete", "a", "--force"},
		{"group"}, {"group", "show"}, {"group", "list", "a"}, {"group", "add"}, {"group", "add", "--interval", "1m"}, {"group", "add", "a", "--name", "b"},
		{"group", "edit", "a"}, {"group", "edit", "--name", "a"}, {"group", "edit", "a", "--interval", "7s"}, {"group", "delete"}, {"group", "delete", "a", "b"},
		{"check"}, {"check", "a", "b"}, {"check", "--help"},
		{"history"}, {"history", "id", "--limit", "0"}, {"history", "a", "b"}, {"history", "a", "--limit"},
		{"avail"}, {"avail", "a", "b"}, {"avail", "a", "--bogus"}, {"buckets"}, {"buckets", "a", "--window"}, {"pause"}, {"resume", "a", "b"},
		{"maint"}, {"maint", "id", "--bogus"}, {"maint", "a", "b"},
		{"maint", "id", "--for", "soon"}, {"maint", "id", "--for", "-5m"}, {"maint", "id", "--for=0s"},
		{"token"}, {"token", "list"}, {"token", "create"}, {"token", "create", "--name", "a", "stray"},
		{"import"}, {"import", "--previw", f}, {"import", f, f},
		{"status-page"}, {"status-page", "create", "--slug", "s"},
		{"backup"}, {"backup", "--data-dir", "d"}, {"restore", "--from", "f"},
		{"update", "--bogus"}, {"update", "stray"},
	}
	for _, args := range cases {
		code, out, errs := runCLI(t, args...)
		if code != ExitUsage {
			t.Errorf("%v: exit %d, want %d (out %q)", args, code, ExitUsage, out)
		}
		if strings.TrimSpace(errs) == "" {
			t.Errorf("%v: exit %d with no message on stderr", args, code)
		}
	}
	if n := rc.count(); n != 0 {
		t.Fatalf("usage errors sent %d requests", n)
	}
}

func TestDaemonUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String()
	l.Close()
	clearEnv(t, closed)
	for _, args := range [][]string{
		{"status"}, {"health"}, {"check", "a"}, {"history", "a"}, {"avail", "a"}, {"buckets", "a"},
		{"pause", "a"}, {"maint", "a"}, {"token", "create", "--name", "a"},
		{"status-page", "create", "--slug", "s", "--title", "T"},
		{"add", "--name", "a", "--target", "192.0.2.1"},
		{"show", "a"}, {"edit", "a", "--name", "n"}, {"edit", "a", "--expect-status", "204"}, {"delete", "a"}, {"delete", "a", "--yes"},
		{"group", "list"}, {"group", "add", "--name", "a"}, {"group", "edit", "a", "--name", "b"}, {"group", "delete", "a"},
	} {
		code, _, errs := runCLI(t, args...)
		if code != ExitUnavailable || !strings.Contains(errs, "cannot reach the daemon") {
			t.Errorf("%v: %d %q", args, code, errs)
		}
	}
	f := filepath.Join(t.TempDir(), "m.yaml")
	_ = os.WriteFile(f, []byte("monitors: []\n"), 0o600)
	if code, _, _ := runCLI(t, "import", f); code != ExitUnavailable {
		t.Errorf("import: %d", code)
	}
}

func TestServerErrorsExitFailed(t *testing.T) {
	fakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
	})
	for _, args := range [][]string{
		{"status"}, {"health"}, {"check", "a"}, {"history", "a"}, {"avail", "a"}, {"buckets", "a"},
		{"pause", "a"}, {"resume", "a"}, {"maint", "a"}, {"token", "create", "--name", "a"},
		{"status-page", "create", "--slug", "s", "--title", "T"},
		{"add", "--name", "a", "--target", "192.0.2.1"},
		{"show", "a"}, {"edit", "a", "--name", "n"}, {"edit", "a", "--expect-status", "204"}, {"delete", "a"}, {"delete", "a", "--yes"},
		{"group", "list"}, {"group", "add", "--name", "a"}, {"group", "edit", "a", "--name", "b"}, {"group", "delete", "a"},
	} {
		if code, out, errs := runCLI(t, args...); code != ExitFailed || out != "" || errs != "boom\n" {
			t.Errorf("%v: exit %d %q %q, want %d with the error on stderr only", args, code, out, errs, ExitFailed)
		}
	}
}

func TestBadRepliesExitFailed(t *testing.T) {
	fakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "not json") })
	for _, args := range [][]string{{"status"}, {"history", "a"}, {"add", "--name", "a", "--target", "192.0.2.1"}} {
		if code, _, errs := runCLI(t, args...); code != ExitFailed || errs == "" {
			t.Errorf("%v: %d %q", args, code, errs)
		}
	}
}

func TestAddReportsFailedFirstCheck(t *testing.T) {
	fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check") {
			http.Error(w, `{"error":"probe failed"}`, http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"id":"m1"}`)
	})
	code, out, errs := runCLI(t, "add", "--name", "a", "--type", "tcp", "--target", "192.0.2.1:22")
	if code != ExitOK || !strings.Contains(out, "created monitor m1") || !strings.Contains(errs, "first check failed") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestRequestsCarryEnvAndEscaping(t *testing.T) {
	rc := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/monitors") {
			_, _ = io.WriteString(w, `{"id":"m1"}`)
			return
		}
		_, _ = io.WriteString(w, "[]")
	})
	t.Setenv("NETWATCH_TOKEN", "nw_example")

	runCLI(t, "check", "a/b")
	r, _ := rc.last()
	if r.URL.EscapedPath() != "/api/v1/monitors/a%2Fb/check" || r.Method != http.MethodPost {
		t.Fatalf("check path: %s %s", r.Method, r.URL.EscapedPath())
	}
	if got := r.Header.Get("Authorization"); got != "Bearer nw_example" {
		t.Fatalf("Authorization = %q", got)
	}

	runCLI(t, "maint", "--for=30m", "m1")
	r, _ = rc.last()
	if r.URL.Path != "/api/v1/monitors/m1/maintenance" || r.URL.Query().Get("duration") != "30m" || r.URL.Query().Has("clear") {
		t.Fatalf("maint: %s", r.URL)
	}
	runCLI(t, "maint", "m1", "--clear")
	r, _ = rc.last()
	if r.URL.Query().Get("clear") != "1" {
		t.Fatalf("maint --clear: %s", r.URL)
	}

	runCLI(t, "avail", "m1", "--window", "1h&x=y")
	r, _ = rc.last()
	if r.URL.Query().Get("window") != "1h&x=y" || r.URL.Query().Has("x") {
		t.Fatalf("avail window not escaped: %s", r.URL)
	}
	// Flags after the monitor id count, as the help text shows them.
	runCLI(t, "buckets", "m1", "--kind", "15m", "--window", "6h")
	r, _ = rc.last()
	if r.URL.Path != "/api/v1/monitors/m1/buckets" || r.URL.Query().Get("kind") != "15m" || r.URL.Query().Get("window") != "6h" {
		t.Fatalf("buckets: %s", r.URL)
	}

	runCLI(t, "add", "--name", "web", "--target", "https://example.com/", "--spread-n", "3", "--expect-status", "204", "--interval", "5m")
	var body app.AddMonitorRequest
	rc.mu.Lock()
	addBody := rc.bodies[len(rc.bodies)-2] // the add, before the first check
	rc.mu.Unlock()
	if err := json.Unmarshal([]byte(addBody), &body); err != nil {
		t.Fatal(err)
	}
	if body.Name != "web" || body.Type != domain.CheckHTTP || body.SpreadN != 3 || body.Params["expect_status"] != "204" || body.Interval.String() != "5m0s" {
		t.Fatalf("add body: %+v", body)
	}

	runCLI(t, "token", "create", "--name", "ops", "--role", "viewer")
	_, tb := rc.last()
	if tb != `{"name":"ops","role":"viewer"}` {
		t.Fatalf("token body: %s", tb)
	}
	runCLI(t, "status-page", "create", "--slug", "s", "--title", "T", "--monitors", "a,b")
	_, sb := rc.last()
	if !strings.Contains(sb, `"monitor_ids":["a","b"]`) || !strings.Contains(sb, `"public":false`) {
		t.Fatalf("status-page body: %s", sb)
	}

	f := filepath.Join(t.TempDir(), "m.json")
	_ = os.WriteFile(f, []byte(`{"monitors":[]}`), 0o600)
	runCLI(t, "import", "--preview", f)
	r, ib := rc.last()
	if r.URL.Query().Get("preview") != "1" || ib != `{"monitors":[]}` || r.Header.Get("Authorization") != "Bearer nw_example" {
		t.Fatalf("import: %s %q", r.URL, ib)
	}
}

func TestUnixSocket(t *testing.T) {
	srv, _ := newDaemon(t)
	sock := filepath.Join(t.TempDir(), "nw.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	// Serve the socket as the daemon does: a same-user peer is admin.
	us := &http.Server{Handler: srv.Config.Handler, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		if auth.SameUser(c) {
			return auth.WithPeerCred(ctx)
		}
		return ctx
	}}
	go func() { _ = us.Serve(l) }()
	t.Cleanup(func() { _ = us.Close() })

	clearEnv(t, "http://127.0.0.1:9") // NETWATCH_SOCK wins over NETWATCH_URL
	t.Setenv("NETWATCH_SOCK", sock)
	if code, out, errs := runCLI(t, "health"); code != ExitOK || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("health over the socket: %d %q %q", code, out, errs)
	}
	if code, out, _ := runCLI(t, "status"); code != ExitOK || out != "no monitors\n" {
		t.Fatalf("status over the socket: %d %q", code, out)
	}
}

func TestBackupAndRestore(t *testing.T) {
	clearEnv(t, "http://127.0.0.1:9")
	data := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(data, "netwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	arch := filepath.Join(t.TempDir(), "b.tgz")
	if code, out, errs := runCLI(t, "backup", "--data-dir", data, "--out", arch); code != ExitOK || strings.TrimSpace(out) != arch {
		t.Fatalf("backup: %d %q %q", code, out, errs)
	}
	dest := filepath.Join(t.TempDir(), "restored")
	if code, _, errs := runCLI(t, "restore", "--data-dir", dest, "--from", arch); code != ExitOK {
		t.Fatalf("restore: %d %q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dest, "netwatch.db")); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := runCLI(t, "restore", "--data-dir", dest, "--from", arch); code != ExitFailed || !strings.Contains(errs, "--force") {
		t.Fatalf("restore into a full dir without --force: %d %q", code, errs)
	}
	if code, _, _ := runCLI(t, "restore", "--data-dir", dest, "--from", arch, "--force"); code != ExitOK {
		t.Fatalf("restore --force: %d", code)
	}
	if code, _, _ := runCLI(t, "backup", "--data-dir", data, "--out", filepath.Join(data, "no", "dir", "b.tgz")); code != ExitFailed {
		t.Fatalf("backup to a bad path: %d", code)
	}
}

func TestUpdateCheckUsesMetadataURL(t *testing.T) {
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"tag_name":"v0.0.1","assets":[]}`)
	}))
	defer meta.Close()
	clearEnv(t, "http://127.0.0.1:9")
	old := buildinfo.Version
	buildinfo.Version = "0.4.0" // a release build; a plain build says dev, older than any release
	t.Cleanup(func() { buildinfo.Version = old })
	code, out, errs := runCLI(t, "update", "--check-only", "--metadata-url", meta.URL)
	var res struct {
		Current         string `json:"current"`
		UpdateAvailable bool   `json:"update_available"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &res) != nil || res.UpdateAvailable || res.Current != buildinfo.Version {
		t.Fatalf("update --check-only: %d %q %q", code, out, errs)
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer down.Close()
	if code, _, errs := runCLI(t, "update", "--metadata-url", down.URL); code != ExitUnavailable || errs == "" {
		t.Fatalf("update with a failing metadata server: %d %q", code, errs)
	}
}

func TestTruncCutsCharactersNotBytes(t *testing.T) {
	if got := trunc("short", 20); got != "short" {
		t.Fatalf("got %q", got)
	}
	if got := trunc("abcdef", 4); got != "abc…" {
		t.Fatalf("got %q", got)
	}
	// Each "é" is two bytes; a byte cut would split one.
	if got := trunc("ééééé", 3); got != "éé…" {
		t.Fatalf("got %q", got)
	}
}

// TestLicenses: whoever has only the executable must be able to read the licenses
// of what is inside it. "make check" compares the text with go.mod.
func TestLicenses(t *testing.T) {
	code, out, errs := runCLI(t, "licenses")
	if code != ExitOK || errs != "" {
		t.Fatalf("exit %d, %q", code, errs)
	}
	for _, want := range []string{"\nnetwatch: LICENSE\n", "Apache License", "\nGo: LICENSE\n", "\ngithub.com/gosnmp/gosnmp: LICENSE\n", "\nmodernc.org/sqlite: LICENSE\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the licenses", want)
		}
	}
}
