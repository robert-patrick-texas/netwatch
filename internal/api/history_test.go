package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"netwatch/internal/domain"
)

// TestHistoryLimitAndUnknownMonitor checks GET /api/v1/monitors/:id: 404 for an
// unknown monitor, an empty list (not null) before any check, and ?limit=.
func TestHistoryLimitAndUnknownMonitor(t *testing.T) {
	c, _, _, _ := adminClient(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(target.Close)

	if out := c.want(404, "GET", "/api/v1/monitors/no-such-id", ""); !strings.Contains(out, "monitor not found") {
		t.Fatalf("unknown monitor: %s", out)
	}
	var m domain.Monitor
	if err := json.Unmarshal([]byte(c.want(201, "POST", "/api/v1/monitors",
		`{"name":"web","type":"http","target":"`+target.URL+`"}`)), &m); err != nil {
		t.Fatal(err)
	}
	id := string(m.ID)
	// AddMonitor may run a first check; count what is there, then add three.
	var before []domain.Observation
	if err := json.Unmarshal([]byte(c.want(200, "GET", "/api/v1/monitors/"+id, "")), &before); err != nil || before == nil {
		t.Fatalf("history before checks must be a list: %v %v", before, err)
	}
	for i := 0; i < 3; i++ {
		c.want(200, "POST", "/api/v1/monitors/"+id+"/check", "")
	}
	var all, two []domain.Observation
	if err := json.Unmarshal([]byte(c.want(200, "GET", "/api/v1/monitors/"+id, "")), &all); err != nil {
		t.Fatal(err)
	}
	if len(all) != len(before)+3 {
		t.Fatalf("history = %d rows, want %d", len(all), len(before)+3)
	}
	if err := json.Unmarshal([]byte(c.want(200, "GET", "/api/v1/monitors/"+id+"?limit=2", "")), &two); err != nil {
		t.Fatal(err)
	}
	if len(two) != 2 || two[0].ID != all[0].ID {
		t.Fatalf("?limit=2 gave %d rows, first %v; want the newest 2", len(two), two)
	}
	for _, bad := range []string{"0", "-1", "1001", "x"} {
		c.want(400, "GET", "/api/v1/monitors/"+id+"?limit="+bad, "")
	}
}
