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

// TestTolerantTreeCutsOnlyTheBadLink checks that each group keeps the interval
// that its good links still give it.
func TestTolerantTreeCutsOnlyTheBadLink(t *testing.T) {
	const own, up = 30 * time.Second, 5 * time.Minute
	root := domain.Group{ID: "root", IntervalNs: int64(up)}
	cases := []struct {
		name     string
		groups   []domain.Group
		problems []string // a part of each problem, in order
		want     map[domain.GroupID]time.Duration
	}{
		{"good tree", []domain.Group{root, {ID: "z", ParentID: ptrGroup("root")}}, nil,
			map[domain.GroupID]time.Duration{"z": up}},
		{"missing parent", []domain.Group{
			{ID: "a", ParentID: ptrGroup("gone")}, {ID: "b", ParentID: ptrGroup("gone"), IntervalNs: int64(own)},
			{ID: "c", ParentID: ptrGroup("b")}, root, {ID: "z", ParentID: ptrGroup("root")},
		}, []string{"(a) has a missing parent (gone)", "(b) has a missing parent (gone)"},
			map[domain.GroupID]time.Duration{"a": domain.DefaultInterval, "b": own, "c": own, "z": up}},
		{"cycle of one", []domain.Group{{ID: "a", ParentID: ptrGroup("a")}, root}, []string{"(a) is in a cycle"},
			map[domain.GroupID]time.Duration{"a": domain.DefaultInterval, "root": up}},
		// "a" hangs below the cycle and is not part of it: its link is good.
		{"group below a cycle", []domain.Group{
			{ID: "a", ParentID: ptrGroup("c")}, {ID: "b", ParentID: ptrGroup("c"), IntervalNs: int64(own)},
			{ID: "c", ParentID: ptrGroup("b")}, root, {ID: "z", ParentID: ptrGroup("root")},
		}, []string{"(b) is in a cycle"},
			map[domain.GroupID]time.Duration{"a": own, "b": own, "c": own, "z": up}},
		{"duplicate", []domain.Group{root, {ID: "root", IntervalNs: int64(own)}}, []string{"(root) is a duplicate"},
			map[domain.GroupID]time.Duration{"root": up}},
	}
	for _, c := range cases {
		tree, problems := TolerantTree(c.groups)
		if len(problems) != len(c.problems) {
			t.Errorf("%s: problems = %q, want %q", c.name, problems, c.problems)
			continue
		}
		for i, want := range c.problems {
			if !strings.Contains(problems[i], want) {
				t.Errorf("%s: problem %q lacks %q", c.name, problems[i], want)
			}
		}
		for g, want := range c.want {
			if got := tree.ResolveInterval(domain.Monitor{PrimaryGroup: g}).Interval; got != want {
				t.Errorf("%s: group %s: interval %v, want %v", c.name, g, got, want)
			}
		}
	}
}

func TestTreeCopiesGroups(t *testing.T) {
	groups := []domain.Group{{ID: "root", IntervalNs: int64(time.Minute)}, {ID: "a", ParentID: ptrGroup("gone")}}
	tree, _ := TolerantTree(groups)
	groups[0].IntervalNs = int64(10 * time.Second)
	if tree.Groups["root"].IntervalNs != int64(time.Minute) {
		t.Fatal("tree must not share the caller's slice")
	}
	if tree.Groups["a"].ParentID != nil || groups[1].ParentID == nil {
		t.Fatal("the link must be cut in the tree, and stay in the caller's list")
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
