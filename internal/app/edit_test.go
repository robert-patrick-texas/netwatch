package app_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/config"
	"netwatch/internal/domain"
	"netwatch/internal/store"
)

// wantInvalid checks that err is the user's mistake, and that it says so.
func wantInvalid(t *testing.T, what string, err error, text string) {
	t.Helper()
	if !errors.As(err, new(domain.InvalidError)) || !strings.Contains(err.Error(), text) {
		t.Errorf("%s: got %v, want an InvalidError with %q", what, err, text)
	}
}

// TestOneValidation gives each bad setting to add, edit and import. All must
// refuse it, in the same words.
func TestOneValidation(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	fast, err := svc.CreateGroup(ctx, "fast", "", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	good := app.AddMonitorRequest{Name: "ok", Type: domain.CheckTCP, Target: "192.0.2.1:443", GroupID: fast.ID}
	m, err := svc.AddMonitor(ctx, good)
	if err != nil {
		t.Fatal(err)
	}
	web := monitor(t, svc, "web")

	for _, c := range []struct {
		name string
		id   domain.MonitorID
		p    app.MonitorPatch
		text string
	}{
		{"no name", m.ID, app.MonitorPatch{Name: new(" ")}, "required"},
		{"no target", m.ID, app.MonitorPatch{Target: new("")}, "required"},
		{"tcp with no port", m.ID, app.MonitorPatch{Target: new("192.0.2.1")}, "needs a host and a port"},
		{"tcp with no host", m.ID, app.MonitorPatch{Target: new(":443")}, "needs a host and a port"},
		{"http with another scheme", web.ID, app.MonitorPatch{Target: new("ftp://example.com/")}, "not an http or https URL"},
		{"http with no host", web.ID, app.MonitorPatch{Target: new("https:///path")}, "not an http or https URL"},
		{"interval", m.ID, app.MonitorPatch{Interval: new(7 * time.Second)}, "invalid interval 7s"},
		{"timeout above its interval", m.ID, app.MonitorPatch{Interval: new(30 * time.Second), Timeout: new(31 * time.Second)}, "the timeout 31s is longer than the interval 30s"},
		{"timeout above the group's interval", m.ID, app.MonitorPatch{Timeout: new(11 * time.Second)}, "the timeout 11s is longer than the interval 10s"},
		{"timeout in the wrong unit", m.ID, app.MonitorPatch{Timeout: new(time.Duration(5))}, "the timeout 5ns is too short"},
		{"negative timeout", m.ID, app.MonitorPatch{Timeout: new(-time.Second)}, "too short"},
		{"spread", m.ID, app.MonitorPatch{SpreadN: new(-1)}, "spread_n must be from 1 to 1000"},
		{"fail threshold", m.ID, app.MonitorPatch{FailThreshold: new(1001)}, "fail_threshold must be from 1"},
		{"recover threshold", m.ID, app.MonitorPatch{RecoverThreshold: new(-2)}, "recover_threshold must be from 1"},
		{"IP family", m.ID, app.MonitorPatch{IPFamily: new(domain.IPFamily("ipx"))}, `unknown IP family "ipx"`},
		{"control character in the name", m.ID, app.MonitorPatch{Name: new("a\x00b")}, "holds a control character"},
		{"control character in the target", m.ID, app.MonitorPatch{Target: new("192.0.2.1\x1b:443")}, "holds a control character"},
		{"control character in a tag", m.ID, app.MonitorPatch{Tags: new([]string{"a\x07"})}, "holds a control character"},
		{"sign-in in the target", web.ID, app.MonitorPatch{Target: new("http://bob:hunter2@192.0.2.1/")}, `the target "http://***@192.0.2.1/" holds a sign-in`},
		{"tag with a comma", m.ID, app.MonitorPatch{Tags: new([]string{"a,b"})}, "holds a comma"},
		{"secret that is not stored", m.ID, app.MonitorPatch{Params: new(map[string]string{"password": "***"})}, "no value is stored"},
	} {
		_, err := svc.EditMonitor(ctx, c.id, c.p)
		wantInvalid(t, "edit, "+c.name, err, c.text)

		req := good
		if c.id == web.ID {
			req.Type, req.Target = domain.CheckHTTP, "http://192.0.2.1/"
		}
		if c.p.Name == nil {
			req.Name = "new"
		}
		set := func(dst, v any) {
			if v := reflect.ValueOf(v); !v.IsNil() {
				reflect.ValueOf(dst).Elem().Set(v.Elem())
			}
		}
		set(&req.Name, c.p.Name)
		set(&req.Target, c.p.Target)
		set(&req.Interval, c.p.Interval)
		set(&req.Timeout, c.p.Timeout)
		set(&req.SpreadN, c.p.SpreadN)
		set(&req.FailThreshold, c.p.FailThreshold)
		set(&req.RecoverThreshold, c.p.RecoverThreshold)
		set(&req.IPFamily, c.p.IPFamily)
		set(&req.Tags, c.p.Tags)
		set(&req.Params, c.p.Params)
		_, err = svc.AddMonitor(ctx, req)
		wantInvalid(t, "add, "+c.name, err, c.text)

		row := config.ImportMonitor{
			Name: req.Name, Type: req.Type, Target: req.Target, Group: "fast", IPFamily: req.IPFamily, Params: req.Params, Tags: req.Tags,
			Interval: req.Interval.String(), Timeout: req.Timeout.String(),
			SpreadN: req.SpreadN, FailThreshold: req.FailThreshold, RecoverThreshold: req.RecoverThreshold,
		}
		for _, preview := range []bool{true, false} {
			res, err := svc.ImportConfig(ctx, config.ImportDoc{Preview: preview, Monitors: []config.ImportMonitor{row}})
			if err != nil || len(res) != 1 || res[0].Action != "error" || !strings.Contains(res[0].Message, c.text) {
				t.Errorf("import (preview %v), %s: %+v %v, want an error with %q", preview, c.name, res, err, c.text)
			}
		}
	}
	_, err = svc.EditMonitor(ctx, m.ID, app.MonitorPatch{GroupID: new(domain.GroupID("none"))})
	wantInvalid(t, "edit, unknown group", err, "group none not found")
	req := good
	req.GroupID = "none"
	_, err = svc.AddMonitor(ctx, req)
	wantInvalid(t, "add, unknown group", err, "group none not found")

	rows, err := svc.ListStatus(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("a refused monitor was stored: %+v %v", rows, err)
	}
	if got, _ := svc.MonitorConfig(ctx, m.ID); got.Target != good.Target || got.Timeout != 0 || got.SpreadN != 1 {
		t.Errorf("a refused edit changed the monitor: %+v", got)
	}
}

func TestEditMonitorChangesOnlyWhatItNames(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	g, err := svc.CreateGroup(ctx, "edge", "", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{
		Name: "web", Type: domain.CheckHTTP, Target: "https://example.com/", Timeout: 5 * time.Second, FailThreshold: 4,
		Params: map[string]string{"authorization": "Bearer s3cret", "method": "GET"}, Tags: []string{" a ", "b", "a", ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Pause(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	want, err := svc.MonitorConfig(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want.GroupID == "" || want.IPFamily != domain.IPAny || want.SpreadN != 1 || want.FailThreshold != 4 || want.RecoverThreshold != 2 ||
		!want.Paused || !slices.Equal(want.Tags, []string{"a", "b"}) || want.Params["authorization"] != "***" {
		t.Fatalf("config after add: %+v", want)
	}

	got, err := svc.EditMonitor(ctx, m.ID, app.MonitorPatch{})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("an empty edit: %+v %v, want %+v", got, err, want)
	}
	got, err = svc.EditMonitor(ctx, m.ID, app.MonitorPatch{
		Name: new("web 2"), Target: new(" https://example.com/new "), GroupID: &g.ID, Timeout: new(20 * time.Second),
		Params: new(map[string]string{"authorization": "***", "expect_status": "204"}), Type: new(domain.CheckHTTP),
	})
	want.Name, want.Target, want.GroupID, want.Timeout = "web 2", "https://example.com/new", g.ID, 20*time.Second
	want.Params = map[string]string{"authorization": "***", "expect_status": "204"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("edit: %+v %v\nwant  %+v", got, err, want)
	}
	if again, err := svc.MonitorConfig(ctx, m.ID); err != nil || !reflect.DeepEqual(again, want) {
		t.Errorf("stored: %+v %v\nwant    %+v", again, err, want)
	}
	stored, err := st.GetMonitor(ctx, m.ID)
	if wantParams := map[string]string{"authorization": "Bearer s3cret", "expect_status": "204"}; err != nil || !maps.Equal(stored.Params, wantParams) {
		t.Errorf("stored params: %v %v", stored.Params, err)
	}

	// 0 and "" go back to the defaults.
	got, err = svc.EditMonitor(ctx, m.ID, app.MonitorPatch{
		Timeout: new(time.Duration(0)), FailThreshold: new(0), GroupID: new(domain.GroupID("")), Tags: new([]string{}), Params: new(map[string]string{}),
	})
	if err != nil || got.Timeout != 0 || got.FailThreshold != domain.DefaultFailThreshold || got.GroupID == g.ID || len(got.Tags) != 0 || len(got.Params) != 0 {
		t.Errorf("back to the defaults: %+v %v", got, err)
	}

	_, err = svc.EditMonitor(ctx, m.ID, app.MonitorPatch{Type: new(domain.CheckTCP)})
	wantInvalid(t, "another type", err, "add a new monitor")
	if _, err := svc.EditMonitor(ctx, "none", app.MonitorPatch{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown monitor: %v", err)
	}
}

// TestSecretsStayWithTheirServer moves a monitor with secrets. The API shows them
// to nobody, so an edit must not send them to a server of the editor's choice.
func TestSecretsStayWithTheirServer(t *testing.T) {
	svc, st := setupSvc(t)
	secrets := map[string]string{"authorization": "Bearer s3cret", "header": "X-Api-Key: k3y"}
	keep := &map[string]string{"authorization": "***", "header": "***", "method": "HEAD"}
	enter := &map[string]string{"authorization": "Bearer new"} // and the header goes
	for _, c := range []struct {
		target string
		params *map[string]string
		ok     bool
	}{
		{"https://example.com/other?q=1", nil, true},
		{"https://EXAMPLE.com:443/", keep, true},
		{"https://example.net/", nil, false},
		{"https://example.net/", keep, false},
		{"https://example.net/", enter, true},
		{"https://example.net/", &map[string]string{}, true},
		{"https://example.net/", &map[string]string{"authorization": "Bearer new", "header": "***"}, false},
		{"https://example.com:8443/", nil, false},
		{"http://example.com/", nil, false},
		{"example.com", nil, false}, // http
	} {
		m, err := svc.AddMonitor(t.Context(), app.AddMonitorRequest{Name: "web", Type: domain.CheckHTTP, Target: "https://example.com/", Params: maps.Clone(secrets)})
		if err != nil {
			t.Fatal(err)
		}
		p := app.MonitorPatch{Target: &c.target}
		if c.params != nil {
			p.Params = new(maps.Clone(*c.params))
		}
		_, err = svc.EditMonitor(t.Context(), m.ID, p)
		if c.ok && err != nil {
			t.Errorf("%s with %v: %v", c.target, c.params, err)
		}
		if !c.ok {
			wantInvalid(t, c.target, err, "enter these parameters again, or remove them: ")
			if stored, err := st.GetMonitor(t.Context(), m.ID); err != nil || !maps.Equal(stored.Params, secrets) {
				t.Errorf("a refused edit changed the parameters: %v %v", stored.Params, err)
			}
		}
	}
	// SNMP: the community goes over the network in clear text, so it must not
	// follow the target either.
	for target, ok := range map[string]bool{"Router1:161": true, "router1:1161": false, "192.0.2.9": false} {
		m, err := svc.AddMonitor(t.Context(), app.AddMonitorRequest{Name: "snmp", Type: domain.CheckSNMP, Target: "router1", Params: map[string]string{"community": "s3cret"}})
		if err != nil {
			t.Fatal(err)
		}
		if config, err := svc.MonitorConfig(t.Context(), m.ID); err != nil || config.Params["community"] != "***" {
			t.Errorf("the settings show the community: %v %v", config.Params, err)
		}
		if _, err = svc.EditMonitor(t.Context(), m.ID, app.MonitorPatch{Target: &target}); ok && err != nil {
			t.Errorf("%s: %v", target, err)
		} else if !ok {
			wantInvalid(t, target, err, "enter these parameters again, or remove them: community")
		}
	}
	plain := monitor(t, svc, "plain")
	if _, err := svc.EditMonitor(t.Context(), plain.ID, app.MonitorPatch{Target: new("https://example.net/")}); err != nil {
		t.Errorf("a monitor with no secret: %v", err)
	}
}

// TestSignInOfAnOldTargetIsHidden has a monitor of 0.1.0, which took a password
// in the target. It must keep working, and nobody may read the password.
func TestSignInOfAnOldTargetIsHidden(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := t.Context()
	m := monitor(t, svc, "web")
	const target, shown = "http://bob:hunter2@192.0.2.1/x?q=a@b", "http://***@192.0.2.1/x?q=a@b"
	stored := func() string {
		t.Helper()
		ep, err := st.GetEndpoint(ctx, m.EndpointID)
		if err != nil {
			t.Fatal(err)
		}
		return ep.Target
	}
	ep, err := st.GetEndpoint(ctx, m.EndpointID)
	if err != nil {
		t.Fatal(err)
	}
	ep.Target = target
	if err := st.UpsertEndpoint(ctx, ep); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.ListStatus(ctx)
	if err != nil || rows[0].Target != shown {
		t.Errorf("status shows %+v %v, want %s", rows, err, shown)
	}
	// An edit that sends back what it read, and one that leaves the target out.
	for _, p := range []app.MonitorPatch{{Name: new("web 2"), Target: new(shown)}, {Name: new("web 3")}} {
		if c, err := svc.EditMonitor(ctx, m.ID, p); err != nil || c.Target != shown || c.Name != *p.Name || stored() != target {
			t.Errorf("edit: %+v %v, stored %s", c, err, stored())
		}
	}
	_, err = svc.EditMonitor(ctx, m.ID, app.MonitorPatch{Target: new("http://***@192.0.2.1/y")})
	wantInvalid(t, "another path with the hidden sign-in", err, "holds a sign-in")

	res, err := svc.ImportConfig(ctx, config.ImportDoc{Monitors: []config.ImportMonitor{{Name: "n", Type: domain.CheckHTTP, Target: target}}})
	if err != nil || len(res) != 1 || res[0].Action != "error" || strings.Contains(res[0].Key+res[0].Message, "hunter2") {
		t.Errorf("import: %+v %v, want an error with no password", res, err)
	}
	doc := config.RedactDoc(config.ImportDoc{Monitors: []config.ImportMonitor{{Target: target}}})
	if doc.Monitors[0].Target != shown {
		t.Errorf("the import answers with %s", doc.Monitors[0].Target)
	}
}

// TestEditsAtTheSameTime changes two settings of one monitor at once, many
// times. Neither edit may write back the old value of the other.
func TestEditsAtTheSameTime(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	m := monitor(t, svc, "web")
	for i := range 50 {
		name, n := "web "+strconv.Itoa(i), i+1
		var wg sync.WaitGroup
		for _, p := range []app.MonitorPatch{{Name: &name}, {SpreadN: &n}} {
			wg.Go(func() {
				if _, err := svc.EditMonitor(ctx, m.ID, p); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if got, err := svc.MonitorConfig(ctx, m.ID); err != nil || got.Name != name || got.SpreadN != n {
			t.Fatalf("round %d lost an edit: %+v %v", i, got, err)
		}
	}
}

// TestEditTakesEffectAtTheNextCheck moves a monitor to another target.
func TestEditTakesEffectAtTheNextCheck(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	answer := func(code int) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(s.Close)
		return s.URL
	}
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "web", Type: domain.CheckHTTP, Target: answer(200)})
	if err != nil {
		t.Fatal(err)
	}
	if obs, err := svc.CheckNow(ctx, m.ID); err != nil || obs.HTTPStatus != 200 {
		t.Fatalf("first check: %+v %v", obs, err)
	}
	if _, err := svc.EditMonitor(ctx, m.ID, app.MonitorPatch{Target: new(answer(204)), Params: new(map[string]string{"expect_status": "204"})}); err != nil {
		t.Fatal(err)
	}
	if obs, err := svc.CheckNow(ctx, m.ID); err != nil || obs.HTTPStatus != 204 || obs.Outcome != domain.OutcomeOK {
		t.Errorf("check after the edit: %+v %v", obs, err)
	}
}

// TestDeleteMonitorDuringItsCheck deletes a monitor that is down, with a notice
// that waits, while a check of it runs. Nothing of it may stay or come back.
func TestDeleteMonitorDuringItsCheck(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	hook, hits, _ := hookServer(t, 200)
	if _, err := svc.UpsertNotifyChannel(ctx, domain.NotifyChannel{Name: "h", Type: "webhook", Enabled: true, Params: map[string]string{"url": hook.URL}}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}, 1), make(chan struct{})
	var hold atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hold.Load() {
			started <- struct{}{}
			<-release
		}
		w.WriteHeader(500)
	}))
	defer target.Close()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "web", Type: domain.CheckHTTP, Target: target.URL, FailThreshold: 1})
	if err != nil {
		t.Fatal(err)
	}
	other := monitor(t, svc, "other")
	if _, err := svc.CheckNow(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(due(t, st, time.Now().Add(time.Hour))); n != 1 {
		t.Fatalf("notices before the delete: %d, want 1", n)
	}

	hold.Store(true)
	checked := make(chan error, 1)
	go func() {
		_, err := svc.CheckNow(ctx, m.ID)
		checked <- err
	}()
	<-started
	if err := svc.DeleteMonitor(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-checked; !errors.Is(err, store.ErrNoMonitor) {
		t.Errorf("the check that ran: %v, want ErrNoMonitor", err)
	}

	rows, err := svc.ListStatus(ctx)
	if err != nil || len(rows) != 1 || rows[0].MonitorID != other.ID {
		t.Errorf("status after the delete: %+v %v", rows, err)
	}
	if obs, err := svc.History(ctx, m.ID, 10); err != nil || len(obs) != 0 {
		t.Errorf("history after the delete: %+v %v", obs, err)
	}
	if incs, err := svc.ListIncidents(ctx, m.ID, 10); err != nil || len(incs) != 0 {
		t.Errorf("incidents after the delete: %+v %v", incs, err)
	}
	if err := svc.DrainOutbox(ctx, reg()); err != nil || hits.Load() != 0 {
		t.Errorf("notices sent after the delete: %d %v", hits.Load(), err)
	}
	if err := svc.DeleteMonitor(ctx, m.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete: %v, want ErrNotFound", err)
	}
}

// deletesBeforeRead deletes a monitor just before its results are read.
type deletesBeforeRead struct{ *store.SQLite }

func (s deletesBeforeRead) ListObservations(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Observation, error) {
	if err := s.DeleteMonitor(ctx, id); err != nil {
		return nil, err
	}
	return s.SQLite.ListObservations(ctx, id, limit)
}

// TestDeleteMonitorAfterItsCheckIsStored: the delete can also come between the
// write of a result and the answer to who asked for the check.
func TestDeleteMonitorAfterItsCheckIsStored(t *testing.T) {
	svc, st := setupSvc(t)
	target := httptest.NewServer(http.NotFoundHandler())
	defer target.Close()
	m, err := svc.AddMonitor(t.Context(), app.AddMonitorRequest{Name: "web", Type: domain.CheckHTTP, Target: target.URL})
	if err != nil {
		t.Fatal(err)
	}
	svc.Scheduler.Store = deletesBeforeRead{st}
	if _, err := svc.CheckNow(t.Context(), m.ID); !errors.Is(err, store.ErrNoMonitor) {
		t.Errorf("the check that ran: %v, want ErrNoMonitor", err)
	}
}

func TestEditAndDeleteGroups(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	root, err := svc.EnsureRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	add := func(name string, parent domain.GroupID, iv time.Duration, tags ...string) domain.Group {
		t.Helper()
		g, err := svc.CreateGroup(ctx, name, parent, iv, tags...)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	a := add("a", root, time.Minute, "prod", "prod")
	b := add("b", a.ID, 0)
	if !slices.Equal(a.Tags, []string{"prod"}) {
		t.Errorf("tags of a new group: %v", a.Tags)
	}

	for name, c := range map[string]struct {
		id   domain.GroupID
		p    app.GroupPatch
		text string
	}{
		"no name":               {a.ID, app.GroupPatch{Name: new("")}, "name is required"},
		"interval":              {a.ID, app.GroupPatch{Interval: new("7s")}, "invalid interval 7s"},
		"interval that is none": {a.ID, app.GroupPatch{Interval: new("often")}, `"often" is not a duration`},
		"cycle":                 {a.ID, app.GroupPatch{ParentID: &b.ID}, "cycle"},
		"own parent":            {a.ID, app.GroupPatch{ParentID: &a.ID}, "cycle"},
		"unknown parent":        {a.ID, app.GroupPatch{ParentID: new(domain.GroupID("none"))}, "missing parent (none)"},
		"tag with a comma":      {a.ID, app.GroupPatch{Tags: new([]string{"x,y"})}, "holds a comma"},
		"root renamed":          {root, app.GroupPatch{Name: new("top")}, "keeps its name"},
		"root moved":            {root, app.GroupPatch{ParentID: &a.ID}, "has no parent"},
		"second root":           {a.ID, app.GroupPatch{Name: new("root"), ParentID: new(domain.GroupID(""))}, `the root group is called "root"`},
	} {
		_, err := svc.EditGroup(ctx, c.id, c.p)
		wantInvalid(t, name, err, c.text)
	}
	_, err = svc.CreateGroup(ctx, "root", "", 0)
	wantInvalid(t, "a second root group", err, `the root group is called "root"`)
	if again, err := svc.EnsureRoot(ctx); err != nil || again != root {
		t.Fatalf("the root group changed: %s %v", again, err)
	}

	// The interval of a group must leave room for the timeouts in it.
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "slow", Type: domain.CheckTCP, Target: "192.0.2.1:1", GroupID: b.ID, Timeout: 45 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.EditGroup(ctx, a.ID, app.GroupPatch{Interval: new("30s")})
	wantInvalid(t, "interval below a timeout", err, `monitor "slow": the timeout 45s is longer than the interval 30s`)

	got, err := svc.EditGroup(ctx, b.ID, app.GroupPatch{Name: new("b2"), ParentID: new(domain.GroupID("")), Interval: new("5m"), Tags: new([]string{"x"})})
	if want := (domain.Group{ID: b.ID, Name: "b2", IntervalNs: int64(5 * time.Minute), Tags: []string{"x"}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("edit: %+v %v, want %+v", got, err, want)
	}
	if got, err = svc.EditGroup(ctx, b.ID, app.GroupPatch{Interval: new("")}); err != nil || got.IntervalNs != 0 || got.Name != "b2" {
		t.Errorf("interval back to inherit: %+v %v", got, err)
	}
	if _, err := svc.EditGroup(ctx, root, app.GroupPatch{Interval: new("5m"), Name: new("root")}); err != nil {
		t.Errorf("interval of the root group: %v", err)
	}
	if _, err := svc.EditGroup(ctx, "none", app.GroupPatch{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown group: %v", err)
	}

	if err := svc.DeleteGroup(ctx, b.ID); !errors.Is(err, store.ErrGroupInUse) {
		t.Errorf("delete a group in use: %v", err)
	}
	if err := svc.DeleteGroup(ctx, root); !errors.Is(err, app.ErrRootGroup) {
		t.Errorf("delete the root group: %v", err)
	}
	if err := svc.DeleteMonitor(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []domain.GroupID{b.ID, a.ID} {
		if err := svc.DeleteGroup(ctx, id); err != nil {
			t.Errorf("delete an empty group: %v", err)
		}
	}
	if err := svc.DeleteGroup(ctx, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if groups, err := st.ListGroups(ctx); err != nil || len(groups) != 1 {
		t.Errorf("groups left: %+v %v", groups, err)
	}
}

// TestEditRepairsBadGroups repairs two bad groups one at a time. Only a direct
// change of the database can make them.
func TestEditRepairsBadGroups(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	for _, id := range []domain.GroupID{"a", "b"} {
		if err := st.UpsertGroup(ctx, domain.Group{ID: id, Name: string(id), ParentID: new(domain.GroupID("gone"))}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := svc.EditGroup(ctx, "a", app.GroupPatch{Name: new("a2")})
	wantInvalid(t, "an edit that repairs nothing", err, "missing parent (gone)")
	for _, id := range []domain.GroupID{"a", "b"} {
		if _, err := svc.EditGroup(ctx, id, app.GroupPatch{ParentID: new(domain.GroupID(""))}); err != nil {
			t.Errorf("repair %s: %v", id, err)
		}
	}
}

// noReadsForEach fails the test when the status list asks the store about one
// monitor at a time.
type noReadsForEach struct {
	*store.SQLite
	t *testing.T
}

func (s noReadsForEach) GetAlertState(context.Context, domain.MonitorID) (domain.AlertState, error) {
	s.t.Error("GetAlertState for one monitor")
	return domain.AlertState{}, nil
}

func (s noReadsForEach) ListObservations(context.Context, domain.MonitorID, int) ([]domain.Observation, error) {
	s.t.Error("ListObservations for one monitor")
	return nil, nil
}

func TestStatusRows(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	top, err := svc.CreateGroup(ctx, "top", "", 0, "prod")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := svc.CreateGroup(ctx, "sub", top.ID, 0, "edge", "web")
	if err != nil {
		t.Fatal(err)
	}
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckTCP, Target: "192.0.2.1:1", GroupID: sub.ID, Tags: []string{"web", "api"}})
	if err != nil {
		t.Fatal(err)
	}
	idle := monitor(t, svc, "idle")
	now := time.Now().UTC()
	for i := range 32 {
		o := domain.Observation{
			ID: domain.ObservationID(domain.NewID()), MonitorID: m.ID, FinishedAt: now.Add(time.Duration(i-32) * time.Second),
			Outcome: domain.OutcomeOK, RTTsNs: []int64{int64(i), int64(i) + 4}, Message: "last", CollectorSelf: i == 31,
		}
		if i == 2 || i == 31 {
			o.Outcome = domain.OutcomeTimeout
		}
		if _, err := st.ApplyObservation(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	svc.Store = noReadsForEach{st, t}
	list, err := svc.ListStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[domain.MonitorID]app.StatusRow{}
	for _, r := range list {
		rows[r.MonitorID] = r
	}
	r := rows[m.ID]
	if r.GroupID != sub.ID || r.Group != "sub" || !slices.Equal(r.Tags, []string{"web", "api", "edge", "prod"}) {
		t.Errorf("group and tags: %q %q %v", r.GroupID, r.Group, r.Tags)
	}
	want := slices.Repeat([]domain.Outcome{domain.OutcomeOK}, 30) // the last 30, oldest first
	want[0], want[29] = domain.OutcomeTimeout, domain.OutcomeNotRun
	if !slices.Equal(r.Recent, want) {
		t.Errorf("recent: %v", r.Recent)
	}
	if r.LastRTTNs != 33 || r.Message != "last" || r.LastOutcome != domain.OutcomeTimeout || r.Target != "192.0.2.1:1" {
		t.Errorf("last check: %+v", r)
	}
	if !r.CollectorDegraded || rows[idle.ID].CollectorDegraded {
		t.Errorf("only the monitor whose last check met a collector fault may show it: %v, idle %v", r.CollectorDegraded, rows[idle.ID].CollectorDegraded)
	}
	if r := rows[idle.ID]; r.State != domain.StateUnknown || r.LastOutcome != "" || !r.LastAt.IsZero() || len(r.Recent) != 0 || r.Group != "root" {
		t.Errorf("a monitor with no check: %+v", r)
	}
}

// TestImportDeletes runs each document as a preview and then for real. Both
// must give the same results, and the preview must change nothing.
func TestImportDeletes(t *testing.T) {
	svc, st := setupSvc(t)
	ctx := context.Background()
	run := func(doc config.ImportDoc, want ...string) {
		t.Helper()
		names := func() []string {
			rows, err := svc.ListStatus(ctx)
			if err != nil {
				t.Fatal(err)
			}
			groups, err := st.ListGroups(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range rows {
				out = append(out, r.Name+" in "+r.Group)
			}
			for _, g := range groups {
				out = append(out, g.Name)
			}
			slices.Sort(out)
			return out
		}
		before := names()
		for _, preview := range []bool{true, false} {
			doc.Preview = preview
			res, err := svc.ImportConfig(ctx, doc)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res {
				got = append(got, r.Action+" "+strings.SplitN(r.Key, "|", 2)[0])
				if r.Action != "create" && r.Action != "delete" && r.Message == "" {
					t.Errorf("no reason: %+v", r)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("preview %v: %q, want %q (%+v)", preview, got, want, res)
			}
			if preview && !slices.Equal(names(), before) {
				t.Errorf("the preview changed the inventory: %q, before %q", names(), before)
			}
		}
	}
	mon := func(name, group string, del bool) config.ImportMonitor {
		return config.ImportMonitor{Name: name, Type: domain.CheckTCP, Target: "192.0.2.1:1", Group: group, Delete: del}
	}
	run(config.ImportDoc{
		Groups:   []config.ImportGroup{{Name: "old"}, {Name: "sub", Parent: "old"}, {Name: "keep"}},
		Monitors: []config.ImportMonitor{mon("a", "sub", false), mon("b", "keep", false)},
	}, "create old", "create sub", "create keep", "create a", "create b")
	// The group rows come first and the parent before its child, yet all go. "a"
	// moves: its row to delete and its new row are in one document.
	run(config.ImportDoc{
		Groups:   []config.ImportGroup{{Name: "old", Delete: true}, {Name: "sub", Delete: true}, {Name: "none", Delete: true}, {Name: "new"}},
		Monitors: []config.ImportMonitor{mon("a", "", true), mon("a", "new", false), mon("none", "", true)},
	}, "create new", "delete a", "create a", "skip none", "delete sub", "skip none", "delete old")
	run(config.ImportDoc{
		Groups: []config.ImportGroup{{Name: "root", Delete: true}, {Name: "keep", Delete: true}, {Name: "root "}},
	}, "skip root ", "error root", "error keep")

	// Two monitors, or two groups, that a row cannot tell apart: it deletes none.
	for range 2 {
		if _, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "twin", Type: domain.CheckTCP, Target: "192.0.2.1:1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateGroup(ctx, "twins", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	run(config.ImportDoc{
		Groups:   []config.ImportGroup{{Name: "twins", Delete: true}},
		Monitors: []config.ImportMonitor{mon("twin", "", true), mon("c", "twins", false)},
	}, "error twin", "error c", "error twins")
}

func TestExamplesImport(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("examples: %v %v", files, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := config.ParseImport(raw)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		doc.Preview = true
		svc, _ := setupSvc(t)
		res, err := svc.ImportConfig(context.Background(), doc)
		if err != nil || len(res) == 0 {
			t.Fatalf("%s: %v %v", f, res, err)
		}
		for _, r := range res {
			if r.Action != "create" {
				t.Errorf("%s: %+v", f, r)
			}
		}
	}
}

func TestStatusPageSlugIsUnique(t *testing.T) {
	svc, _ := setupSvc(t)
	ctx := context.Background()
	sp, err := svc.UpsertStatusPage(ctx, domain.StatusPage{Slug: "ops", Title: "Ops"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.UpsertStatusPage(ctx, domain.StatusPage{Slug: "OPS", Title: "Other"})
	wantInvalid(t, "a slug in use", err, `another status page has the slug "ops"`)
	sp.Title = "Ops 2"
	if _, err := svc.UpsertStatusPage(ctx, sp); err != nil {
		t.Errorf("update of a page: %v", err)
	}
}
