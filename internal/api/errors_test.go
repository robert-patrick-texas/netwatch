package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/domain"
	"netwatch/internal/schedule"
	"netwatch/internal/store"
)

// wantError checks the status and that the body is {"error": "..."} sent as JSON.
func wantError(t *testing.T, what string, rec *httptest.ResponseRecorder, code int) string {
	t.Helper()
	var body map[string]string
	err := json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != code || err != nil || body["error"] == "" || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("%s: got %d %q %q, want %d with a JSON error", what, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), code)
	}
	return body["error"]
}

func TestErrorsAreJSON(t *testing.T) {
	c, srv, _, st := adminClient(t)
	_, viewer, err := (&auth.Auther{Store: st}).CreateToken(context.Background(), "v", domain.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	admin := map[string]string{"Authorization": "Bearer " + c.secret}

	// No token, a role that is too low, and a write from another site.
	wantError(t, "no token", do(c.h, route{method: "GET", path: "/api/v1/status"}, nil), 401)
	wantError(t, "viewer writes", do(c.h, route{method: "POST", path: "/api/v1/groups"}, map[string]string{"Authorization": "Bearer " + viewer}), 403)
	wantError(t, "cross-site", do(c.h, route{method: "POST", path: "/api/v1/groups"},
		map[string]string{"Authorization": "Bearer " + c.secret, "Sec-Fetch-Site": "cross-site"}), 403)

	// Unknown paths under /api/ are not the web UI's.
	for _, path := range []string{"/api/", "/api/v1/", "/api/v1/nope", "/api/v2/status", "/api/v1/monitors/", "/api/v1/tokens/x", "/api/v1/monitors/x/nope"} {
		wantError(t, path, do(c.h, route{method: "GET", path: path}, admin), 404)
	}

	// Each path names its methods when it gets a wrong one. No route uses PUT.
	for _, p := range srv.Patterns() {
		method, path, _ := strings.Cut(p, " ")
		path = strings.NewReplacer("{id}", "x", "{slug...}", "x").Replace(path)
		rec := do(c.h, route{method: "PUT", path: path}, admin)
		wantError(t, "PUT "+path, rec, 405)
		if allow := strings.Split(rec.Header().Get("Allow"), ", "); !slices.Contains(allow, method) {
			t.Errorf("PUT %s: Allow = %q, want %s in it", path, allow, method)
		}
	}
	if rec := do(c.h, route{method: "PUT", path: "/api/v1/groups"}, admin); rec.Header().Get("Allow") != "GET, HEAD, POST" {
		t.Errorf("Allow of /api/v1/groups = %q", rec.Header().Get("Allow"))
	}
}

// TestUnknownMonitorIs404 asks each monitor route for a monitor that does not exist.
func TestUnknownMonitorIs404(t *testing.T) {
	c, srv, _, _ := adminClient(t)
	for _, p := range srv.Patterns() {
		method, path, _ := strings.Cut(p, " ")
		if !strings.HasPrefix(path, "/api/v1/monitors/{id}") {
			continue
		}
		path = strings.Replace(path, "{id}", "none", 1)
		rec := do(c.h, route{method: method, path: path}, map[string]string{"Authorization": "Bearer " + c.secret})
		if msg := wantError(t, method+" "+path, rec, 404); msg != "monitor not found" {
			t.Errorf("%s %s: error %q", method, path, msg)
		}
	}
}

// TestNamesThatNothingHas asks for IDs and slugs that PostgreSQL cannot even look up.
func TestNamesThatNothingHas(t *testing.T) {
	c, _, _, _ := adminClient(t)
	admin := map[string]string{"Authorization": "Bearer " + c.secret}
	for _, bad := range []string{"%00", "a%00b", "%ff"} {
		for _, rt := range []route{
			{method: "GET", path: "/api/v1/monitors/" + bad}, {method: "GET", path: "/api/v1/monitors/" + bad + "/config"},
			{method: "DELETE", path: "/api/v1/groups/" + bad}, {method: "DELETE", path: "/api/v1/status-pages/" + bad},
			{method: "GET", path: "/status/" + bad}, {method: "GET", path: "/api/v1/public/status/" + bad},
		} {
			wantError(t, rt.method+" "+rt.path, do(c.h, rt, admin), 404)
		}
	}
}

// TestStreamHidesTheCause opens the live stream while the database is gone.
func TestStreamHidesTheCause(t *testing.T) {
	srv, _, st := setupAPI(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/v1/events", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req.WithContext(auth.WithPeerCred(req.Context())))
	if out := rec.Body.String(); !strings.HasPrefix(out, "event: error\ndata: {\"error\":\"the daemon failed") || strings.Contains(out, "sql") {
		t.Errorf("stream: %q", out)
	}
}

// TestCheckInProgressIs409 asks for a check while one of the same monitor runs.
func TestCheckInProgressIs409(t *testing.T) {
	c, _, svc, _ := adminClient(t)
	started, release := make(chan struct{}, 1), make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		started <- struct{}{}
		<-release
	}))
	defer target.Close()
	m, err := svc.AddMonitor(context.Background(), app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: target.URL})
	if err != nil {
		t.Fatal(err)
	}
	check := func() *httptest.ResponseRecorder {
		return do(c.h, route{method: "POST", path: "/api/v1/monitors/" + string(m.ID) + "/check"}, map[string]string{"Authorization": "Bearer " + c.secret})
	}
	first := make(chan int, 1)
	go func() { first <- check().Code }()
	<-started
	wantError(t, "second check", check(), 409)
	close(release)
	if code := <-first; code != 200 {
		t.Errorf("first check: %d", code)
	}
}

// TestErrorCodes checks which status each kind of error gets.
func TestErrorCodes(t *testing.T) {
	srv, _, _ := setupAPI(t)
	boom := errors.New("boom")
	for _, e := range []struct {
		err  error
		code int
	}{
		{boom, 500},
		{fmt.Errorf("group g: %w", store.ErrNotFound), 404},
		{domain.Invalidf("bad name"), 400},
		{fmt.Errorf("monitor m: %w", store.ErrNoMonitor), 404},
		{fmt.Errorf("group g: %w", store.ErrGroupInUse), 409},
		{app.ErrRootGroup, 409},
		{fmt.Errorf("monitor m: %w", schedule.ErrWaits), 503},
	} {
		rec := httptest.NewRecorder()
		srv.WriteError(rec, e.err)
		// The text of a failure is for the log: it can name the database and its user.
		if msg := wantError(t, e.err.Error(), rec, e.code); (msg == e.err.Error()) == (e.code == 500) {
			t.Errorf("%v: the client reads %q", e.err, msg)
		}
	}
}

// TestStoreFailureIsNot401 checks that a good token gets a 500 when the database
// fails. A 401 would tell its user that the token is bad.
func TestStoreFailureIsNot401(t *testing.T) {
	c, _, _, st := adminClient(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	rec := do(c.h, route{method: "GET", path: "/api/v1/status"}, map[string]string{"Authorization": "Bearer " + c.secret})
	if msg := wantError(t, "good token", rec, 500); strings.Contains(msg, "sql") {
		t.Errorf("the error shows its cause to a caller that is not known: %q", msg)
	}
	wantError(t, "no token", do(c.h, route{method: "GET", path: "/api/v1/status"}, nil), 401)
}

// TestStoreFailureIsNot400 checks that a write the database cannot take is not
// blamed on its sender.
func TestStoreFailureIsNot400(t *testing.T) {
	srv, _, st := setupAPI(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		"/api/v1/monitors":        `{"name":"m","type":"http","target":"http://192.0.2.1/"}`,
		"/api/v1/groups":          `{"name":"g"}`,
		"/api/v1/tokens":          `{"name":"t"}`,
		"/api/v1/notify/channels": `{"name":"c","type":"webhook","params":{"url":"http://192.0.2.1/"}}`,
		"/api/v1/status-pages":    `{"slug":"s","title":"S"}`,
		"/api/v1/import":          "monitors: []\n",
	} {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req.WithContext(auth.WithPeerCred(req.Context())))
		wantError(t, "POST "+path, rec, 500)
	}
}

// TestBadWindowIsRefused checks that a time the API cannot read is an error,
// not an answer for some other time.
func TestBadWindowIsRefused(t *testing.T) {
	c, _, svc, _ := adminClient(t)
	m, err := svc.AddMonitor(context.Background(), app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "http://192.0.2.1/"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"/availability", "/buckets"} {
		path := "/api/v1/monitors/" + string(m.ID) + sub
		for _, bad := range []string{
			"window=soon", "window=0s", "window=-1h", "window=7d",
			"from=yesterday", "to=now", "from=2026-01-01", "from=2026-01-01T00:00:00Z&to=x",
			"from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z",
			"from=2026-01-01T00:00:00Z&to=2026-01-01T00:00:00Z",
			"from=2026-01-01T00:00:00Z&window=soon",
			"to=9999-12-31T23:59:59-23:59", "from=0000-01-01T00:00:00%2B23:59", "to=0000-01-02T00:00:00Z&window=48h", // no such year in JSON
		} {
			c.want(400, "GET", path+"?"+bad, "")
		}
		for _, good := range []string{"", "window=90m", "to=2026-01-02T00:00:00Z", "to=2026-01-02T00:00:00Z&window=1h",
			"from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00%2B02:00"} {
			c.want(200, "GET", path+"?"+good, "")
		}
	}
	c.want(400, "GET", "/api/v1/monitors/"+string(m.ID)+"/buckets?kind=5m", "")
	c.want(200, "GET", "/api/v1/monitors/"+string(m.ID)+"/buckets?kind=15m", "")

	// The report covers what was asked for.
	var rep domain.AvailabilityReport
	out := c.want(200, "GET", "/api/v1/monitors/"+string(m.ID)+"/availability?to=2026-01-02T00:00:00Z&window=1h", "")
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if got := rep.WindowEnd.Sub(rep.WindowStart).String(); got != "1h0m0s" || rep.WindowEnd.Format("2006-01-02T15:04") != "2026-01-02T00:00" {
		t.Errorf("window: %s to %s", rep.WindowStart, rep.WindowEnd)
	}
}

// TestEmptyListsAreLists checks that a list with nothing in it is [], not null.
func TestEmptyListsAreLists(t *testing.T) {
	c, _, svc, _ := adminClient(t)
	for _, path := range []string{"/api/v1/status", "/api/v1/monitors", "/api/v1/notify/channels", "/api/v1/status-pages"} {
		if out := strings.TrimSpace(c.want(200, "GET", path, "")); out != "[]" {
			t.Errorf("%s with nothing in it: %s", path, out)
		}
	}
	rec := do(c.h, route{method: "GET", path: "/api/v1/events"}, map[string]string{"Authorization": "Bearer " + c.secret})
	if !strings.Contains(rec.Body.String(), `"rows":[]`) {
		t.Errorf("snapshot with no monitors: %s", rec.Body.String())
	}

	m, err := svc.AddMonitor(context.Background(), app.AddMonitorRequest{Name: "m", Type: domain.CheckHTTP, Target: "http://192.0.2.1/"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"", "/buckets", "/incidents"} {
		if out := strings.TrimSpace(c.want(200, "GET", "/api/v1/monitors/"+string(m.ID)+sub, "")); out != "[]" {
			t.Errorf("monitor%s with nothing in it: %s", sub, out)
		}
	}

	if out := c.want(201, "POST", "/api/v1/status-pages", `{"slug":"empty","title":"E","public":true}`); !strings.Contains(out, `"monitor_ids":[]`) {
		t.Errorf("status page with no monitors: %s", out)
	}
	if out := c.want(200, "GET", "/api/v1/public/status/empty", ""); !strings.Contains(out, `"monitors":[]`) {
		t.Errorf("public status page with no monitors: %s", out)
	}
	if out := c.want(200, "POST", "/api/v1/import", "monitors: []\n"); !strings.Contains(out, `"results":[]`) {
		t.Errorf("import of nothing: %s", out)
	}
}
