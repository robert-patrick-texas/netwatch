package policy

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestResolveIntervalDeepTree(t *testing.T) {
	groups := []domain.Group{
		{ID: "root", IntervalNs: int64(5 * time.Minute)},
		{ID: "mid", ParentID: ptrGroup("root")},
		{ID: "leaf", ParentID: ptrGroup("mid")},
	}
	tree, err := NewTree(groups)
	if err != nil {
		t.Fatal(err)
	}
	m := domain.Monitor{ID: "m1", PrimaryGroup: "leaf"}
	if ev := tree.ResolveInterval(m); ev.Interval != 5*time.Minute || ev.Source != "group:root" {
		t.Fatalf("from root: %+v", ev)
	}
	// The nearest group with an interval wins.
	tree.Groups["mid"].IntervalNs = int64(30 * time.Second)
	if ev := tree.ResolveInterval(m); ev.Interval != 30*time.Second || ev.Source != "group:mid" {
		t.Fatalf("from mid: %+v", ev)
	}
}

func TestResolveIntervalDefault(t *testing.T) {
	tree, err := NewTree([]domain.Group{{ID: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []domain.GroupID{"root", "missing", ""} {
		ev := tree.ResolveInterval(domain.Monitor{PrimaryGroup: g})
		if ev.Interval != domain.DefaultInterval || ev.Source != "default" {
			t.Fatalf("group %q: %+v", g, ev)
		}
	}
}

func TestNewTreeRejectsBadTrees(t *testing.T) {
	cases := map[string][]domain.Group{
		"self cycle":     {{ID: "a", ParentID: ptrGroup("a")}},
		"three cycle":    {{ID: "a", ParentID: ptrGroup("c")}, {ID: "b", ParentID: ptrGroup("a")}, {ID: "c", ParentID: ptrGroup("b")}},
		"missing parent": {{ID: "a", ParentID: ptrGroup("gone")}},
		"duplicate":      {{ID: "a"}, {ID: "a"}},
	}
	for name, groups := range cases {
		if _, err := NewTree(groups); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	_, err := NewTree(cases["self cycle"])
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle error: %v", err)
	}
	if _, err := NewTree(nil); err != nil {
		t.Fatalf("empty tree: %v", err)
	}
}

func TestNewTreeCopiesGroups(t *testing.T) {
	groups := []domain.Group{{ID: "root", IntervalNs: int64(time.Minute)}}
	tree, err := NewTree(groups)
	if err != nil {
		t.Fatal(err)
	}
	groups[0].IntervalNs = int64(10 * time.Second)
	if tree.Groups["root"].IntervalNs != int64(time.Minute) {
		t.Fatal("tree must not share the caller's slice")
	}
}

func TestMergeTags(t *testing.T) {
	tree, err := NewTree([]domain.Group{
		{ID: "root", Tags: []string{"prod", "dc1"}},
		{ID: "web", ParentID: ptrGroup("root"), Tags: []string{"web", "prod"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := tree.MergeTags(domain.Monitor{PrimaryGroup: "web", Tags: []string{"api", "web"}})
	want := []string{"api", "web", "prod", "dc1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if got := tree.MergeTags(domain.Monitor{PrimaryGroup: "missing"}); got != nil {
		t.Fatalf("no tags: %v", got)
	}
}
