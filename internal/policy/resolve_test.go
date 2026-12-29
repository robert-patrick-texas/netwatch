package policy

import (
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestResolveInterval_Inheritance(t *testing.T) {
	root := domain.Group{ID: "root", Name: "root", IntervalNs: int64(30 * time.Second)}
	child := domain.Group{ID: "child", Name: "child", ParentID: ptrGroup("root")}
	tree, _ := TolerantTree([]domain.Group{root, child})
	m := domain.Monitor{ID: "m1", PrimaryGroup: "child"}
	ev := tree.ResolveInterval(m)
	if ev.Interval != 30*time.Second || ev.Source != "group:root" {
		t.Fatalf("got %+v", ev)
	}
	m.IntervalNs = int64(10 * time.Second)
	ev = tree.ResolveInterval(m)
	if ev.Interval != 10*time.Second || ev.Source != "monitor" {
		t.Fatalf("got %+v", ev)
	}
}

func ptrGroup(id domain.GroupID) *domain.GroupID { return &id }
