package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"netwatch/internal/domain"
)

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

// TestMonitorEditAndDeleteOverHTTP follows one monitor from its start to its end.
func TestMonitorEditAndDeleteOverHTTP(t *testing.T) {
	c, _, _, st := adminClient(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	t.Cleanup(target.Close)
	g := decode[domain.Group](t, c.want(201, "POST", "/api/v1/groups", `{"name":"edge","interval":"30s","tags":["prod"]}`))
	m := decode[domain.Monitor](t, c.want(201, "POST", "/api/v1/monitors", `{"name":"web","type":"http","target":"`+target.URL+`",
		"group_id":"`+string(g.ID)+`","timeout":5000000000,"fail_threshold":1,"recover_threshold":4,"tags":["api"],
		"params":{"authorization":"Bearer s3cret","method":"GET"}}`))
	path := "/api/v1/monitors/" + string(m.ID)

	want := `{"id":"` + string(m.ID) + `","name":"web","type":"http","target":"` + target.URL + `","ip_family":"any","group_id":"` + string(g.ID) +
		`","interval":0,"timeout":5000000000,"spread_n":1,"fail_threshold":1,"recover_threshold":4,` +
		`"params":{"authorization":"***","method":"GET"},"tags":["api"],"paused":false,"maintenance_until":null}`
	if got := strings.TrimSpace(c.want(200, "GET", path+"/config", "")); got != want {
		t.Fatalf("config:\n%s\nwant\n%s", got, want)
	}
	// The answer to an edit is the new config. "***" keeps the secret.
	want = strings.NewReplacer(`"web"`, `"web 2"`, `"interval":0`, `"interval":60000000000`, `"method":"GET"`, `"expect_status":"204"`,
		`["api"]`, `[]`).Replace(want)
	edit := `{"name":"web 2","interval":60000000000,"tags":[],"type":"http","params":{"authorization":"***","expect_status":"204"},"target":null}`
	if got := strings.TrimSpace(c.want(200, "PATCH", path, edit)); got != want {
		t.Fatalf("after the edit:\n%s\nwant\n%s", got, want)
	}
	if got := strings.TrimSpace(c.want(200, "GET", path+"/config", "")); got != want {
		t.Fatalf("stored:\n%s\nwant\n%s", got, want)
	}
	if stored, err := st.GetMonitor(t.Context(), m.ID); err != nil || stored.Params["authorization"] != "Bearer s3cret" {
		t.Fatalf("secret after the edit: %+v %v", stored.Params, err)
	}

	for body, text := range map[string]string{
		`{"type":"tcp"}`:                      "add a new monitor",
		`{"intervall":60000000000}`:           `unknown field "intervall"`,
		`{"paused":true}`:                     `unknown field "paused"`,
		`{"interval":"1m"}`:                   "interval",
		`{"timeout":61000000000}`:             "longer than the interval 1m0s",
		`{"group_id":"none"}`:                 "group none not found",
		`{"params":{"bot_token":"***"}}`:      "no value is stored",
		`{"name":"half","target":"ftp://x/"}`: "not an http or https URL",
		`not json`:                            "request body",
		``:                                    "request body",
	} {
		if out := c.want(400, "PATCH", path, body); !strings.Contains(out, text) && !strings.Contains(out, strings.ReplaceAll(text, `"`, `\"`)) {
			t.Errorf("PATCH %s: %s, want %q", body, out, text)
		}
	}
	if got := strings.TrimSpace(c.want(200, "GET", path+"/config", "")); got != want {
		t.Fatalf("a refused edit changed the monitor:\n%s", got)
	}

	// The check uses the new settings, and the rows show the new fields.
	c.want(200, "POST", path+"/check", "")
	row := statusRow(t, c, string(m.ID))
	if row.State != domain.StateHealthy || row.GroupID != g.ID || row.Group != "edge" || len(row.Recent) != 1 || row.Recent[0] != domain.OutcomeOK {
		t.Fatalf("status row: %+v", row)
	}
	events := do(c.h, route{method: "GET", path: "/api/v1/events"}, map[string]string{"Authorization": "Bearer " + c.secret}).Body.String()
	for _, field := range []string{`"group_id":"` + string(g.ID) + `"`, `"group":"edge"`, `"tags":["prod"]`, `"recent":["ok"]`} {
		if !strings.Contains(events, field) {
			t.Errorf("the event lacks %s: %s", field, events)
		}
	}

	if out := c.want(200, "DELETE", path, ""); strings.TrimSpace(out) != `{"ok":"true"}` {
		t.Errorf("delete: %s", out)
	}
	c.want(404, "DELETE", path, "")
	c.want(404, "GET", path, "")
	if out := strings.TrimSpace(c.want(200, "GET", "/api/v1/status", "")); out != "[]" {
		t.Errorf("status after the delete: %s", out)
	}
}

// TestNewMonitorRowHasLists checks that a row with no check and no tag has
// lists that are empty, not null.
func TestNewMonitorRowHasLists(t *testing.T) {
	c, _, _, _ := adminClient(t)
	c.want(201, "POST", "/api/v1/monitors", `{"name":"m","type":"tcp","target":"192.0.2.1:1"}`)
	if out := c.want(200, "GET", "/api/v1/status", ""); !strings.Contains(out, `"group":"root","tags":[],"recent":[]`) {
		t.Errorf("row: %s", out)
	}
}

func TestGroupEditAndDeleteOverHTTP(t *testing.T) {
	c, _, _, _ := adminClient(t)
	groups := decode[[]domain.Group](t, c.want(200, "GET", "/api/v1/groups", ""))
	if len(groups) != 1 {
		t.Fatalf("groups at the start: %+v", groups)
	}
	root := "/api/v1/groups/" + string(groups[0].ID)
	a := decode[domain.Group](t, c.want(201, "POST", "/api/v1/groups", `{"name":"a","interval":"30s"}`))
	b := decode[domain.Group](t, c.want(201, "POST", "/api/v1/groups", `{"name":"b","parent_id":"`+string(a.ID)+`"}`))
	pathA, pathB := "/api/v1/groups/"+string(a.ID), "/api/v1/groups/"+string(b.ID)

	out := c.want(200, "PATCH", pathB, `{"name":"b2","interval":"5m","tags":["x"]}`)
	if want := `{"id":"` + string(b.ID) + `","parent_id":"` + string(a.ID) + `","name":"b2","interval_ns":300000000000,"tags":["x"]}`; strings.TrimSpace(out) != want {
		t.Errorf("edit: %s want %s", out, want)
	}
	if got := decode[domain.Group](t, c.want(200, "PATCH", pathB, `{"interval":""}`)); got.IntervalNs != 0 || got.Name != "b2" {
		t.Errorf("inherit: %+v", got)
	}
	for _, r := range [][2]string{
		{pathA, `{"parent_id":"` + string(b.ID) + `"}`}, {pathA, `{"parent_id":"none"}`}, {pathA, `{"interval":"7s"}`},
		{pathA, `{"interval":30000000000}`}, {pathA, `{"intervall":"30s"}`}, {pathA, `{"name":""}`},
		{root, `{"name":"top"}`}, {root, `{"parent_id":"` + string(a.ID) + `"}`},
	} {
		c.want(400, "PATCH", r[0], r[1])
	}
	c.want(200, "PATCH", root, `{"interval":"5m"}`)
	c.want(404, "PATCH", "/api/v1/groups/none", `{"name":"x"}`)

	c.want(409, "DELETE", pathA, "") // it holds b
	c.want(409, "DELETE", root, "")
	c.want(404, "DELETE", "/api/v1/groups/none", "")
	c.want(200, "DELETE", pathB, "")
	c.want(200, "DELETE", pathA, "")
	c.want(404, "DELETE", pathA, "")
}

func TestImportDeleteOverHTTP(t *testing.T) {
	c, _, _, _ := adminClient(t)
	c.want(200, "POST", "/api/v1/import", "groups: [{name: edge}]\nmonitors: [{name: m, type: tcp, target: '192.0.2.1:1', group: edge, timeout: 5s, tags: [a]}]\n")
	doc := "groups: [{name: edge, delete: true}]\nmonitors: [{name: m, type: tcp, target: '192.0.2.1:1', delete: true}]\n"
	const want = `"results":[{"kind":"monitor","key":"m|tcp|192.0.2.1:1","action":"delete"},{"kind":"group","key":"edge","action":"delete"}]`
	if out := c.want(200, "POST", "/api/v1/import?preview=1", doc); !strings.Contains(out, want) {
		t.Errorf("preview: %s", out)
	}
	if out := c.want(200, "GET", "/api/v1/status", ""); !strings.Contains(out, `"tags":["a"]`) {
		t.Errorf("the preview deleted the monitor: %s", out)
	}
	if out := c.want(200, "POST", "/api/v1/import", doc); !strings.Contains(out, want) {
		t.Errorf("import: %s", out)
	}
	if out := c.want(200, "GET", "/api/v1/groups", "") + c.want(200, "GET", "/api/v1/status", ""); strings.Contains(out, "edge") || strings.Contains(out, "192.0.2.1") {
		t.Errorf("after the import: %s", out)
	}
}
