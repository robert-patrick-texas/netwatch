package app_test

import (
	"context"
	"reflect"
	"testing"

	"netwatch/internal/config"
	"netwatch/internal/domain"
)

// TestImportPreviewMatchesImport checks that a preview reports the rows a real
// import would refuse, and that a monitor naming an unknown group is refused.
func TestImportPreviewMatchesImport(t *testing.T) {
	doc := config.ImportDoc{
		Groups: []config.ImportGroup{
			{Name: "edge", Interval: "30s"},
			{Name: "edge-child", Parent: "edge"}, // parent planned in the same file
			{Name: "lost", Parent: "nowhere"},
			{Name: "badiv", Interval: "often"},
		},
		Monitors: []config.ImportMonitor{
			{Name: "ok", Type: domain.CheckHTTP, Target: "http://192.0.2.9/", Group: "edge-child"},
			{Name: "nogroup", Type: domain.CheckHTTP, Target: "http://192.0.2.9/", Group: "typo"},
			{Name: "badiv", Type: domain.CheckHTTP, Target: "http://192.0.2.9/", Interval: "often"},
			{Name: "badtype", Type: "gopher", Target: "x"},
			{Name: "notarget", Type: domain.CheckTCP},
		},
	}
	actions := func(rs []config.RowResult) map[string]string {
		out := map[string]string{}
		for _, r := range rs {
			out[r.Kind+":"+r.Key] = r.Action
		}
		return out
	}
	svc, _ := setupSvc(t)
	ctx := context.Background()
	preview := doc
	preview.Preview = true
	pres, err := svc.ImportConfig(ctx, preview)
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.ImportConfig(ctx, doc)
	if err != nil {
		t.Fatal(err)
	}
	if p, r := actions(pres), actions(res); !reflect.DeepEqual(p, r) {
		t.Fatalf("preview and import differ:\npreview %v\nimport  %v", p, r)
	}
	got := actions(res)
	for _, k := range []string{"group:lost", "group:badiv",
		"monitor:" + config.MonitorKey("nogroup", domain.CheckHTTP, "http://192.0.2.9/"),
		"monitor:" + config.MonitorKey("badtype", "gopher", "x"),
		"monitor:" + config.MonitorKey("notarget", domain.CheckTCP, "")} {
		if got[k] != "error" {
			t.Errorf("%s = %q, want error", k, got[k])
		}
	}
	if k := "monitor:" + config.MonitorKey("ok", domain.CheckHTTP, "http://192.0.2.9/"); got[k] != "create" {
		t.Errorf("%s = %q, want create (%v)", k, got[k], got)
	}
}
