package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
)

// want runs a command that must end with this code. It returns both outputs.
func want(t *testing.T, code int, args ...string) string {
	t.Helper()
	got, out, errs := runCLI(t, args...)
	if got != code {
		t.Fatalf("%v: exit %d, want %d: %q %q", args, got, code, out, errs)
	}
	return out + errs
}

func contains(t *testing.T, what, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("%s lacks %q:\n%s", what, p, out)
		}
	}
}

func TestShowEditDelete(t *testing.T) {
	srv, svc := newDaemon(t)
	clearEnv(t, srv.URL)
	want(t, ExitOK, "group", "add", "--name", "edge", "--interval", "30s")
	want(t, ExitOK, "add", "--name", "web", "--target", fixture(t), "--group", "edge", "--timeout", "5s", "--fail-threshold", "5", "--recover-threshold", "1",
		"--tags", "a,b", "--param", "authorization=Bearer s3cret", "--param", "method=GET", "--expect-status", "200", "--ip-family", "ipv4")
	id := string(statusRows(t)[0].MonitorID)

	out := want(t, ExitOK, "show", id)
	for _, line := range []string{
		"id                " + id, "name              web", "type              http", "group             edge", "interval          from the group",
		"timeout           5s", "spread-n          1", "fail-threshold    5", "recover-threshold 1", "ip-family         ipv4", "tags              a, b",
		"params            authorization=***", "                  expect_status=200", "                  method=GET", "paused            no", "maintenance       no",
	} {
		contains(t, "show", out, line+"\n")
	}
	contains(t, "show --json", want(t, ExitOK, "show", "--json", id), `"fail_threshold": 5`, `"authorization": "***"`)

	config := func() app.MonitorConfig {
		t.Helper()
		c, err := svc.MonitorConfig(t.Context(), domain.MonitorID(id))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := config()
	contains(t, "edit", want(t, ExitOK, "edit", id, "--name", "web 2", "--interval", "1m"), "name              web 2\n", "interval          1m\n")
	before.Name, before.Interval = "web 2", time.Minute
	if got := config(); !reflect.DeepEqual(got, before) {
		t.Errorf("edit changed more than its flags:\n%+v\nwant\n%+v", got, before)
	}
	// Parameters: one set, one removed, the others kept with their secret.
	want(t, ExitOK, "edit", "--expect-status", "204", "--param", "method=", id)
	m, err := svc.Store.GetMonitor(t.Context(), domain.MonitorID(id))
	if err != nil || len(m.Params) != 2 || m.Params["authorization"] != "Bearer s3cret" || m.Params["expect_status"] != "204" {
		t.Errorf("params after the edit: %v %v", m.Params, err)
	}
	want(t, ExitOK, "edit", id, "--spread-n", "4", "--recover-threshold", "4")
	want(t, ExitOK, "edit", id, "--group", "root", "--interval", "0", "--timeout", "0", "--tags", "",
		"--spread-n", "0", "--fail-threshold", "0", "--recover-threshold", "0")
	if c := config(); c.Interval != 0 || c.Timeout != 0 || len(c.Tags) != 0 || c.GroupID == before.GroupID ||
		c.SpreadN != 1 || c.FailThreshold != domain.DefaultFailThreshold || c.RecoverThreshold != domain.DefaultRecoverThreshold {
		t.Errorf("back to the defaults: %+v", c)
	}

	contains(t, "timeout above the interval", want(t, ExitFailed, "edit", id, "--timeout", "2m"), "the timeout 2m0s is longer than the interval 1m0s")
	contains(t, "unknown group", want(t, ExitFailed, "edit", id, "--group", "nowhere"), `no group has the name or ID "nowhere"`)
	contains(t, "unknown monitor", want(t, ExitFailed, "show", "none"), "monitor not found")

	// Without --yes, delete says what would go, and nothing goes.
	contains(t, "delete without --yes", want(t, ExitUsage, "delete", id), `"web 2"`, "history", "Nothing is deleted", "netwatch delete "+id+" --yes")
	if len(statusRows(t)) != 1 {
		t.Fatal("delete without --yes deleted the monitor")
	}
	contains(t, "delete", want(t, ExitOK, "delete", id, "--yes"), "deleted monitor "+id)
	if len(statusRows(t)) != 0 {
		t.Fatal("delete --yes left the monitor")
	}
	contains(t, "second delete", want(t, ExitFailed, "delete", "--yes", id), "monitor not found")
}

func TestGroupCommands(t *testing.T) {
	srv, svc := newDaemon(t)
	clearEnv(t, srv.URL)
	contains(t, "add", want(t, ExitOK, "group", "add", "--name", "eu", "--interval", "30s", "--tags", "prod,eu"), "created group ", `"eu"`)
	want(t, ExitOK, "group", "add", "--name", "paris", "--parent", "eu")
	group := func(name string) domain.Group {
		t.Helper()
		groups, err := svc.Store.ListGroups(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		g, err := findGroup(groups, name)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	eu := group("eu")
	out := want(t, ExitOK, "group", "list")
	contains(t, "list", out, "eu                   parent=—                    interval=30s      prod,eu\n", "paris                parent=eu                   interval=inherit\n")
	contains(t, "list --json", want(t, ExitOK, "group", "list", "--json"), `"interval_ns": 30000000000`)

	want(t, ExitOK, "group", "edit", "paris", "--name", "lyon", "--interval", "5m")
	if g := group("lyon"); g.ParentID == nil || *g.ParentID != eu.ID || g.IntervalNs != int64(5*time.Minute) {
		t.Errorf("after the edit: %+v", g)
	}
	want(t, ExitOK, "group", "edit", string(group("lyon").ID), "--parent", "", "--interval", "0", "--tags", "x")
	if g := group("lyon"); g.ParentID != nil || g.IntervalNs != 0 || len(g.Tags) != 1 {
		t.Errorf("after the second edit: %+v", g)
	}
	want(t, ExitOK, "group", "edit", "lyon", "--parent", "eu")
	contains(t, "cycle", want(t, ExitFailed, "group", "edit", "eu", "--parent", "lyon"), "cycle")
	contains(t, "delete in use", want(t, ExitFailed, "group", "delete", "eu"), "still holds")
	contains(t, "delete the root", want(t, ExitFailed, "group", "delete", "root"), "cannot be deleted")
	want(t, ExitOK, "group", "delete", "lyon")
	contains(t, "delete", want(t, ExitOK, "group", "delete", string(eu.ID)), `deleted group `+string(eu.ID)+` "eu"`)
	contains(t, "unknown", want(t, ExitFailed, "group", "delete", "eu"), `no group has the name or ID "eu"`)

	// Two groups with one name: only the ID tells them apart.
	want(t, ExitOK, "group", "add", "--name", "twin")
	want(t, ExitOK, "group", "add", "--name", "twin")
	contains(t, "twins", want(t, ExitFailed, "group", "delete", "twin"), `2 groups are called "twin": give the ID`)
}

// TestURLWithPath runs the commands against a daemon behind a path, as a
// reverse proxy serves it.
func TestURLWithPath(t *testing.T) {
	srv, _ := newDaemon(t)
	proxy := httptest.NewServer(http.StripPrefix("/netwatch", srv.Config.Handler))
	t.Cleanup(proxy.Close)
	for _, base := range []string{proxy.URL + "/netwatch", proxy.URL + "/netwatch/"} {
		clearEnv(t, base)
		contains(t, "health", want(t, ExitOK, "health"), `"ok":true`)
		want(t, ExitOK, "add", "--name", "web", "--target", fixture(t))
		id := string(statusRows(t)[0].MonitorID)
		contains(t, "history", want(t, ExitOK, "history", id), `"outcome": "ok"`)
		contains(t, "edit", want(t, ExitOK, "edit", id, "--name", "web 2"), "web 2")
		want(t, ExitOK, "group", "list")
		want(t, ExitOK, "delete", id, "--yes")
	}
	clearEnv(t, proxy.URL) // the path is missing: a plain 404 of the proxy
	contains(t, "wrong path", want(t, ExitFailed, "status"), "404 Not Found")
}

// TestRedirectedDeleteIsNoSuccess: a delete that a proxy redirects must not
// turn into a read that works.
func TestRedirectedDeleteIsNoSuccess(t *testing.T) {
	secure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "[]") }))
	t.Cleanup(secure.Close)
	fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secure.URL+r.URL.Path, http.StatusMovedPermanently)
	})
	out := want(t, ExitFailed, "delete", "m1", "--yes")
	contains(t, "redirected delete", out, secure.URL+"/api/v1/monitors/m1", "set NETWATCH_URL")
	contains(t, "redirected status", want(t, ExitOK, "status"), "no monitors")
}

// TestSlowRequestsGetTheirTime: a spread check takes a whole interval, and the
// daemon stops an import when the CLI stops waiting for it.
func TestSlowRequestsGetTheirTime(t *testing.T) {
	defer func(d time.Duration) { requestWait = d }(requestWait)
	fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/monitors") {
			requestWait = time.Nanosecond // from here on, only a slow request has the time to end
		}
		_, _ = io.WriteString(w, `{"id":"m1","spread_n":5,"outcome":"ok"}`)
	})
	contains(t, "add", want(t, ExitOK, "add", "--name", "a", "--target", "192.0.2.1", "--spread-n", "5"), "takes up to one interval", "outcome=ok")
	want(t, ExitUnavailable, "health")
	want(t, ExitOK, "check", "m1")
	f := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(f, []byte("monitors: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, ExitOK, "import", f)
	if slowWait < 15*time.Minute {
		t.Errorf("a check gets %s, less than the longest interval", slowWait)
	}
}

func TestAddSendsEachSetting(t *testing.T) {
	srv, svc := newDaemon(t)
	clearEnv(t, srv.URL)
	want(t, ExitOK, "add", "--type", "tcp", "--name", "db", "--target", "127.0.0.1:1", "--interval", "30s", "--timeout", "1s", "--spread-n", "1")
	c, err := svc.MonitorConfig(t.Context(), statusRows(t)[0].MonitorID)
	if err != nil || c.Type != domain.CheckTCP || c.Interval != 30*time.Second || c.Timeout != time.Second || c.IPFamily != domain.IPAny || len(c.Params) != 0 {
		t.Errorf("config: %+v %v", c, err)
	}
	contains(t, "tcp with no port", want(t, ExitFailed, "add", "--type", "tcp", "--name", "x", "--target", "192.0.2.1"), "needs a host and a port")
}
