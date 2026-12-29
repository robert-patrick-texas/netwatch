package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestParseImportYAMLAndJSON(t *testing.T) {
	yamlDoc := `
version: 1
groups:
  - name: edge
    interval: 30s
monitors:
  - name: web
    type: http
    target: https://example.com/
    interval: 1m
    spread_n: 3
    group: edge
    params: {expect_status: "200"}
`
	jsonDoc := `{"version":1,"groups":[{"name":"edge","interval":"30s"}],
"monitors":[{"name":"web","type":"http","target":"https://example.com/","interval":"1m","spread_n":3,"group":"edge","params":{"expect_status":"200"}}]}`
	for name, raw := range map[string]string{"yaml": yamlDoc, "json": jsonDoc} {
		t.Run(name, func(t *testing.T) {
			doc, err := ParseImport([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			if doc.Version != 1 || len(doc.Groups) != 1 || len(doc.Monitors) != 1 {
				t.Fatalf("doc = %+v", doc)
			}
			m := doc.Monitors[0]
			if m.Name != "web" || m.Type != domain.CheckHTTP || m.Target != "https://example.com/" ||
				m.Interval != "1m" || m.SpreadN != 3 || m.Group != "edge" || m.Params["expect_status"] != "200" {
				t.Fatalf("monitor = %+v", m)
			}
			if g := doc.Groups[0]; g.Name != "edge" || g.Interval != "30s" {
				t.Fatalf("group = %+v", g)
			}
		})
	}
}

func TestParseImportVersionAndErrors(t *testing.T) {
	doc, err := ParseImport([]byte("monitors: []\n"))
	if err != nil || doc.Version != 1 {
		t.Fatalf("missing version should mean 1: %+v %v", doc, err)
	}
	if doc, err := ParseImport(nil); err != nil || doc.Version != 1 {
		t.Fatalf("empty input: %+v %v", doc, err)
	}
	bad := map[string]string{
		"version 2 yaml":        "version: 2\n",
		"version 2 json":        `{"version":2}`,
		"broken json":           `{"version":`,
		"json array":            `[{"name":"x"}]`,
		"broken yaml":           "monitors: [\n",
		"misspelled yaml field": "monitors:\n  - name: a\n    type: tcp\n    target: 192.0.2.1:22\n    intervall: 1m\n",
		"misspelled json field": `{"monitors":[{"name":"a","type":"tcp","target":"192.0.2.1:22","intervall":"1m"}]}`,
		"unknown top field":     "monitor:\n  - name: a\n",
	}
	for name, raw := range bad {
		if _, err := ParseImport([]byte(raw)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestExampleFileImportsCleanly(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "monitors.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := ParseImport(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Monitors) == 0 || len(doc.Groups) == 0 {
		t.Fatalf("example has no rows: %+v", doc)
	}
	// Examples use documentation names and addresses only.
	for _, banned := range []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("example names the public resolver %s; use 192.0.2.0/24", banned)
		}
	}
}

func TestMonitorKey(t *testing.T) {
	for _, space := range []string{"", " "} { // a stored name and target have none around them
		if got := MonitorKey(space+"web", domain.CheckHTTP, "https://example.com/"+space); got != "web|http|https://example.com/" {
			t.Errorf("got %q", got)
		}
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "0": 0, "30s": 30 * time.Second, "1m30s": 90 * time.Second} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("%q: got %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"soon", "30", "1 m"} {
		if _, err := ParseDuration(in); !errors.As(err, new(domain.InvalidError)) {
			t.Errorf("%q: %v, want an InvalidError", in, err)
		}
	}
}

func TestRedactDocDoesNotTouchInput(t *testing.T) {
	doc := ImportDoc{Monitors: []ImportMonitor{{Name: "a", Params: map[string]string{"password": "hunter2", "qtype": "A"}}}}
	out := RedactDoc(doc)
	if out.Monitors[0].Params["password"] == "hunter2" {
		t.Fatalf("secret not redacted: %v", out.Monitors[0].Params)
	}
	if out.Monitors[0].Params["qtype"] != "A" {
		t.Fatalf("plain param changed: %v", out.Monitors[0].Params)
	}
	if doc.Monitors[0].Params["password"] != "hunter2" {
		t.Fatalf("RedactDoc changed its input: %v", doc.Monitors[0].Params)
	}
}
