package api_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"netwatch/internal/api"
	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/domain"
	"netwatch/internal/store"
	"netwatch/internal/web"
)

type client struct {
	t      *testing.T
	h      http.Handler
	secret string
}

func (c client) call(method, path, body string) (int, string) {
	c.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.RemoteAddr = "192.0.2.50:40000"
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (c client) want(code int, method, path, body string) string {
	c.t.Helper()
	got, out := c.call(method, path, body)
	if got != code {
		c.t.Fatalf("%s %s: want %d, got %d: %s", method, path, code, got, out)
	}
	return out
}

func adminClient(t *testing.T) (client, *api.Server, *app.Service, *store.SQLite) {
	t.Helper()
	srv, svc, st := setupAPI(t)
	_, secret, err := (&auth.Auther{Store: st}).CreateToken(context.Background(), "admin", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	return client{t: t, h: srv.Handler(), secret: secret}, srv, svc, st
}

func statusRow(t *testing.T, c client, id string) app.StatusRow {
	t.Helper()
	var rows []app.StatusRow
	if err := json.Unmarshal([]byte(c.want(200, "GET", "/api/v1/status", "")), &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if string(r.MonitorID) == id {
			return r
		}
	}
	t.Fatalf("monitor %s not in status", id)
	return app.StatusRow{}
}

// TestParityOperationsOverHTTP walks each operation of docs/PARITY.md
// through the HTTP API.
func TestParityOperationsOverHTTP(t *testing.T) {
	c, _, _, st := adminClient(t)
	ctx := context.Background()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(target.Close)

	// Add monitor: secrets in params come back redacted.
	var m domain.Monitor
	out := c.want(201, "POST", "/api/v1/monitors",
		`{"name":"web","type":"http","target":"`+target.URL+`","params":{"password":"pw","method":"GET"}}`)
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if m.Params["password"] != "***" || m.Params["method"] != "GET" || strings.Contains(out, "pw") {
		t.Fatalf("add response must redact secrets: %s", out)
	}
	id := string(m.ID)
	c.want(400, "POST", "/api/v1/monitors", `{"name":"x","type":"gopher","target":"t"}`)
	c.want(400, "POST", "/api/v1/monitors", `{"name":""}`)
	c.want(400, "POST", "/api/v1/monitors", `not json`)

	// Check now, then history.
	var obs domain.Observation
	if err := json.Unmarshal([]byte(c.want(200, "POST", "/api/v1/monitors/"+id+"/check", "")), &obs); err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeOK {
		t.Fatalf("check against a loopback 200: %+v", obs)
	}
	var hist []domain.Observation
	if err := json.Unmarshal([]byte(c.want(200, "GET", "/api/v1/monitors/"+id, "")), &hist); err != nil || len(hist) == 0 {
		t.Fatalf("history: %v %v", hist, err)
	}

	// Pause and resume.
	c.want(200, "POST", "/api/v1/monitors/"+id+"/pause", "")
	if !statusRow(t, c, id).Paused {
		t.Fatal("pause not shown")
	}
	c.want(200, "POST", "/api/v1/monitors/"+id+"/resume", "")
	if statusRow(t, c, id).Paused {
		t.Fatal("resume not shown")
	}

	// Maintenance: set, clear, and refuse a bad duration.
	c.want(200, "POST", "/api/v1/monitors/"+id+"/maintenance?duration=30m", "")
	if !statusRow(t, c, id).Maintenance {
		t.Fatal("maintenance not shown")
	}
	c.want(200, "POST", "/api/v1/monitors/"+id+"/maintenance?clear=1", "")
	if statusRow(t, c, id).Maintenance {
		t.Fatal("maintenance not cleared")
	}
	c.want(400, "POST", "/api/v1/monitors/"+id+"/maintenance?duration=soon", "")
	c.want(400, "POST", "/api/v1/monitors/"+id+"/maintenance?duration=-5m", "")
	if statusRow(t, c, id).Maintenance {
		t.Fatal("a refused duration must not start maintenance")
	}

	// Availability, buckets, incidents.
	c.want(200, "GET", "/api/v1/monitors/"+id+"/availability?window=1h", "")
	c.want(200, "GET", "/api/v1/monitors/"+id+"/availability?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", "")
	c.want(200, "GET", "/api/v1/monitors/"+id+"/buckets?kind=1m&window=1h", "")
	c.want(200, "GET", "/api/v1/monitors/"+id+"/incidents", "")

	// Groups.
	var g domain.Group
	if err := json.Unmarshal([]byte(c.want(201, "POST", "/api/v1/groups", `{"name":"edge","interval":"30s"}`)), &g); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.want(200, "GET", "/api/v1/groups", ""), `"edge"`) {
		t.Fatal("group not listed")
	}
	c.want(400, "POST", "/api/v1/groups", `{"name":"bad","interval":"often"}`)
	c.want(400, "POST", "/api/v1/groups", `{"name":"orphan","parent_id":"none"}`)
	c.want(400, "POST", "/api/v1/groups", `{"name":""}`)

	// Tokens: the secret shows once; the list holds no secret or hash.
	var created struct {
		Token  domain.APIToken `json:"token"`
		Secret string          `json:"secret"`
	}
	if err := json.Unmarshal([]byte(c.want(201, "POST", "/api/v1/tokens", `{"name":"ci"}`)), &created); err != nil {
		t.Fatal(err)
	}
	if created.Secret == "" || created.Token.Role != domain.RoleOperator {
		t.Fatalf("token create: %+v", created)
	}
	list := c.want(200, "GET", "/api/v1/tokens", "")
	if strings.Contains(list, created.Secret) || strings.Contains(list, auth.HashSecret(created.Secret)) || strings.Contains(list, "hash") {
		t.Fatalf("token list leaks: %s", list)
	}
	c.want(400, "POST", "/api/v1/tokens", `{"name":"x","role":"root"}`)
	ci := client{t: t, h: c.h, secret: created.Secret}
	ci.want(200, "GET", "/api/v1/status", "")
	c.want(200, "POST", "/api/v1/tokens/"+created.Token.ID+"/revoke", "")
	ci.want(401, "GET", "/api/v1/status", "")
	c.want(404, "POST", "/api/v1/tokens/none/revoke", "")

	// Import: preview creates nothing; apply creates the monitor.
	doc := "monitors:\n  - name: imported\n    type: http\n    target: http://192.0.2.1/\n"
	out = c.want(200, "POST", "/api/v1/import?preview=1", doc)
	if !strings.Contains(out, `"preview":true`) || strings.Contains(c.want(200, "GET", "/api/v1/status", ""), "imported") {
		t.Fatalf("preview: %s", out)
	}
	c.want(200, "POST", "/api/v1/import", doc)
	if !strings.Contains(c.want(200, "GET", "/api/v1/status", ""), "imported") {
		t.Fatal("import did not create the monitor")
	}
	c.want(400, "POST", "/api/v1/import", "version: 9\n")
	out = c.want(200, "POST", "/api/v1/import?preview=1", "monitors:\n  - {name: s, type: http, target: http://192.0.2.1/, params: {password: s3cret}}\n")
	if strings.Contains(out, "s3cret") {
		t.Fatalf("import answer leaks: %s", out)
	}

	// Notify channels: redacted on write and on read; a redacted value sent
	// back keeps the stored secret.
	var ch domain.NotifyChannel
	out = c.want(201, "POST", "/api/v1/notify/channels",
		`{"name":"hook","type":"webhook","params":{"url":"https://example.com/hook","token":"s3cret"}}`)
	if err := json.Unmarshal([]byte(out), &ch); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "s3cret") || strings.Contains(out, "example.com/hook") {
		t.Fatalf("channel create leaks: %s", out)
	}
	if list := c.want(200, "GET", "/api/v1/notify/channels", ""); strings.Contains(list, "s3cret") || strings.Contains(list, "example.com/hook") {
		t.Fatalf("channel list leaks: %s", list)
	}
	c.want(201, "POST", "/api/v1/notify/channels",
		`{"id":"`+ch.ID+`","name":"hook2","type":"webhook","params":{"url":"***","token":"***","note":"x"}}`)
	c.want(400, "POST", "/api/v1/notify/channels", `{"name":"p","type":"pager"}`)
	stored, err := st.GetNotifyChannel(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Params["url"] != "https://example.com/hook" || stored.Params["token"] != "s3cret" || stored.Name != "hook2" {
		t.Fatalf("update overwrote secrets with the redaction mark: %+v", stored.Params)
	}
}

func TestStatusPagesOverHTTP(t *testing.T) {
	c, _, svc, _ := adminClient(t)
	ctx := context.Background()
	shown, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "shown <i>", Type: domain.CheckHTTP, Target: "http://192.0.2.1/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "hidden-one", Type: domain.CheckHTTP, Target: "http://192.0.2.2/"}); err != nil {
		t.Fatal(err)
	}
	var sp domain.StatusPage
	out := c.want(201, "POST", "/api/v1/status-pages",
		`{"slug":"Ops","title":"Ops & <b>","public":true,"monitor_ids":["`+string(shown.ID)+`"]}`)
	if err := json.Unmarshal([]byte(out), &sp); err != nil {
		t.Fatal(err)
	}
	c.want(201, "POST", "/api/v1/status-pages", `{"slug":"private","title":"P","public":false}`)
	c.want(400, "POST", "/api/v1/status-pages", `{"slug":"","title":""}`)
	if !strings.Contains(c.want(200, "GET", "/api/v1/status-pages", ""), `"ops"`) {
		t.Fatal("page not listed")
	}

	anon := client{t: t, h: c.h}
	pub := anon.want(200, "GET", "/api/v1/public/status/ops", "")
	if !strings.Contains(pub, "shown") || strings.Contains(pub, "hidden-one") ||
		strings.Contains(pub, "192.0.2") || strings.Contains(pub, string(shown.ID)) {
		t.Fatalf("public JSON must show only its own monitors, by name and state: %s", pub)
	}
	page := anon.want(200, "GET", "/status/OPS", "")
	if strings.Contains(page, "<b>") || strings.Contains(page, "<i>") || !strings.Contains(page, "&lt;i&gt;") ||
		strings.Contains(page, "hidden-one") {
		t.Fatalf("public HTML: %s", page)
	}
	anon.want(404, "GET", "/api/v1/public/status/private", "")
	anon.want(404, "GET", "/status/private", "")
	anon.want(404, "GET", "/status/none", "")

	c.want(405, "GET", "/api/v1/status-pages/"+sp.ID, "")
	c.want(404, "DELETE", "/api/v1/status-pages/", "")
	c.want(200, "DELETE", "/api/v1/status-pages/"+sp.ID, "")
	anon.want(404, "GET", "/status/ops", "")
}

func TestMethodsAndUnknownPaths(t *testing.T) {
	c, _, svc, _ := adminClient(t)
	m, err := svc.AddMonitor(context.Background(), app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "http://192.0.2.1/"})
	if err != nil {
		t.Fatal(err)
	}
	id := string(m.ID)
	for _, rt := range []struct {
		code         int
		method, path string
	}{
		{405, "PUT", "/api/v1/monitors"},
		{405, "GET", "/api/v1/monitors/" + id + "/pause"},
		{405, "POST", "/api/v1/monitors/" + id + "/availability"},
		{405, "GET", "/api/v1/import"},
		{405, "PUT", "/api/v1/tokens"},
		{405, "DELETE", "/api/v1/notify/channels"},
		{405, "PUT", "/api/v1/status-pages"},
		{404, "GET", "/api/v1/monitors/"},
		{405, "PUT", "/api/v1/monitors/" + id},
		{404, "POST", "/api/v1/monitors/" + id + "/bogus"},
		{404, "GET", "/api/v1/tokens/x"},
	} {
		c.want(rt.code, rt.method, rt.path, "")
	}
	big := `{"name":"big","type":"http","target":"http://192.0.2.1/","host_name":"` + strings.Repeat("a", 1<<20) + `"}`
	c.want(400, "POST", "/api/v1/monitors", big)
	c.want(400, "POST", "/api/v1/import", "monitors: []\n#"+strings.Repeat("a", 3<<20))
}

func TestHealthReadyMetrics(t *testing.T) {
	c, _, svc, _ := adminClient(t)
	svc.Scheduler.Metrics.ScheduleLagNs.Store(int64(1500 * time.Millisecond))
	svc.Scheduler.Metrics.GroupProblems.Store(2)
	anon := client{t: t, h: c.h}
	var ready map[string]any
	if err := json.Unmarshal([]byte(anon.want(200, "GET", "/api/v1/ready", "")), &ready); err != nil || ready["ready"] != true {
		t.Fatalf("ready: %v %v", ready, err)
	}
	var health struct {
		LagNs         int64 `json:"schedule_lag_ns"`
		GroupProblems int64 `json:"group_problems"`
	}
	if err := json.Unmarshal([]byte(anon.want(200, "GET", "/api/v1/health", "")), &health); err != nil || health.LagNs != 1_500_000_000 || health.GroupProblems != 2 {
		t.Fatalf("health: %+v %v", health, err)
	}
	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("metrics content type: %q", rec.Header().Get("Content-Type"))
	}
	for _, name := range []string{"netwatch_info{version=", "netwatch_spool_full 0", "netwatch_probe_starts_total", "go_goroutines",
		"netwatch_schedule_lag_seconds 1.5\n", "netwatch_group_problems 2\n"} {
		if !strings.Contains(body, name) {
			t.Fatalf("metrics lacks %s:\n%s", name, body)
		}
	}
}

func TestWebAssetsAndHeaders(t *testing.T) {
	c, _, _, _ := adminClient(t)
	cases := map[string]string{"/": "text/html", "/app.js": "javascript", "/styles.css": "text/css"}
	for path, ctype := range cases {
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, req)
		if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), ctype) {
			t.Errorf("%s: code=%d type=%q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	for _, path := range []string{"/", "/status/x", "/api/v1/health", "/api/v1/status"} {
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, req)
		h := rec.Header()
		if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "script-src") {
			t.Errorf("%s: CSP %q", path, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers %v", path, h)
		}
	}
	// The UI loads no inline script, so the CSP does not block it.
	idx, err := fs.ReadFile(web.Assets, "static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`<script>|<script [^>]*>[^<]|\son[a-z]+=`).Match(idx) {
		t.Fatal("index.html has inline script; the CSP would block it")
	}
}

// TestUICallsMatchAPI reads the calls in the web UI's scripts, such as
// "POST monitors/{id}/check", and checks that a route serves each one.
func TestUICallsMatchAPI(t *testing.T) {
	srv, _, _ := setupAPI(t)
	served := map[string]bool{}
	for _, pattern := range srv.Patterns() {
		served[strings.Replace(pattern, " /api/v1/", " ", 1)] = true
	}
	names, err := fs.Glob(web.Assets, "static/*.js")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, name := range names {
		js, err := fs.ReadFile(web.Assets, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?:call|request)\("([A-Z]+ [^"]+)"`).FindAllSubmatch(js, -1) {
			calls++
			if !served[string(m[1])] {
				t.Errorf("%s calls %s, which no route serves", name, m[1])
			}
		}
	}
	if calls < 10 {
		t.Fatalf("found only %d API calls in the web UI", calls)
	}
}

func TestSSECleanShutdown(t *testing.T) {
	srv, _, st := setupAPI(t)
	srv.SSEInterval = 10 * time.Millisecond
	_, secret, err := (&auth.Auther{Store: st}).CreateToken(context.Background(), "v", domain.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan struct{})
	h := srv.Handler()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		if r.URL.Path == "/api/v1/events" {
			close(returned)
		}
	}))
	t.Cleanup(hs.Close)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/events?token="+secret, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	if resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatal("nginx would hold the events back: X-Accel-Buffering is not no")
	}
	events := readSSEEvents(t, resp.Body, 3, 5*time.Second)
	if len(events) < 3 || events[0] != "snapshot" || events[1] != "update" {
		t.Fatalf("want snapshot then updates, got %v", events)
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE handler still running after the client left")
	}
}

// TestRevokedTokenEndsItsStream keeps a stream open while its token is revoked.
func TestRevokedTokenEndsItsStream(t *testing.T) {
	srv, _, st := setupAPI(t)
	srv.SSEInterval = 10 * time.Millisecond
	tok, secret, err := (&auth.Auther{Store: st}).CreateToken(t.Context(), "v", domain.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := bufio.NewReader(resp.Body)
	for line := ""; line != "event: update\n"; {
		if line, err = body.ReadString('\n'); err != nil {
			t.Fatalf("no update from a stream with a good token: %v", err)
		}
	}
	if err := st.RevokeToken(t.Context(), tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		t.Fatalf("the stream did not end after its token was revoked: %v", err)
	}
}

// brokenStore can be read, but takes no results.
type brokenStore struct{ store.Store }

func (brokenStore) InTx(context.Context, func(store.Store) error) error { return driver.ErrBadConn }

// TestDatabaseDown checks what an outside monitor sees of it: not ready, while
// the daemon itself goes on.
func TestDatabaseDown(t *testing.T) {
	c, _, svc, st := adminClient(t)
	target := httptest.NewServer(http.NotFoundHandler())
	defer target.Close()
	m, err := svc.AddMonitor(t.Context(), app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: target.URL})
	if err != nil {
		t.Fatal(err)
	}
	svc.Scheduler.Store = brokenStore{st}
	if out := c.want(503, "POST", "/api/v1/monitors/"+string(m.ID)+"/check", ""); !strings.Contains(out, "waits in the spool") {
		t.Errorf("check now: %s", out)
	}
	if out := c.want(503, "GET", "/api/v1/ready", ""); !strings.Contains(out, `"ready":false`) || !strings.Contains(out, `"database_down":true`) {
		t.Errorf("ready: %s", out)
	}
	if out := c.want(200, "GET", "/api/v1/health", ""); !strings.Contains(out, `"ok":true`) || !strings.Contains(out, `"database_down":true`) {
		t.Errorf("health: %s", out)
	}
	if out := c.want(200, "GET", "/metrics", ""); !strings.Contains(out, "netwatch_database_down 1\n") {
		t.Errorf("metrics: %s", out)
	}
}
