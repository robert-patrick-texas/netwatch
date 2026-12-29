package policy

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"netwatch/internal/domain"
)

// Tree holds the groups by ID. It has no cycle, so every way up ends.
type Tree struct {
	Groups map[domain.GroupID]*domain.Group
}

// NewTree builds the tree for a write. It refuses a duplicate group, a missing
// parent and a cycle.
func NewTree(groups []domain.Group) (*Tree, error) {
	t, problems := TolerantTree(groups)
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return t, nil
}

// TolerantTree builds the tree for a read, so that one bad group cannot stop
// every monitor. It leaves out a duplicate group and cuts a link to a missing
// parent. It cuts a cycle at its first group in the list. The second result
// names each problem, in the order of the list.
func TolerantTree(groups []domain.Group) (*Tree, []string) {
	t := &Tree{Groups: make(map[domain.GroupID]*domain.Group, len(groups))}
	var problems []string
	for _, g := range groups {
		if t.Groups[g.ID] != nil {
			problems = append(problems, fmt.Sprintf("group %q (%s) is a duplicate", g.Name, g.ID))
			continue
		}
		t.Groups[g.ID] = &g
	}
	for i := range groups {
		g := t.Groups[groups[i].ID]
		switch {
		case g.ParentID == nil:
		case t.Groups[*g.ParentID] == nil:
			problems = append(problems, fmt.Sprintf("group %q (%s) has a missing parent (%s)", g.Name, g.ID, *g.ParentID))
			g.ParentID = nil
		case t.inCycle(g.ID):
			problems = append(problems, fmt.Sprintf("group %q (%s) is in a cycle of parents", g.Name, g.ID))
			g.ParentID = nil
		}
	}
	return t, problems
}

// inCycle says whether the way up from id comes back to id. A way up has no
// more steps than there are groups, unless it runs into a cycle without id.
func (t *Tree) inCycle(id domain.GroupID) bool {
	at := id
	for range t.Groups {
		g := t.Groups[at]
		if g == nil || g.ParentID == nil {
			return false
		}
		if at = *g.ParentID; at == id {
			return true
		}
	}
	return false
}

// ResolveInterval returns effective interval and source label.
func (t *Tree) ResolveInterval(m domain.Monitor) domain.EffectiveValue {
	if m.IntervalNs > 0 {
		return domain.EffectiveValue{
			Interval: time.Duration(m.IntervalNs),
			Source:   "monitor",
		}
	}
	id := m.PrimaryGroup
	for {
		g := t.Groups[id]
		if g == nil {
			break
		}
		if g.IntervalNs > 0 {
			return domain.EffectiveValue{
				Interval: time.Duration(g.IntervalNs),
				Source:   "group:" + string(g.ID),
			}
		}
		if g.ParentID == nil {
			break
		}
		id = *g.ParentID
	}
	return domain.EffectiveValue{Interval: domain.DefaultInterval, Source: "default"}
}

// MergeTags unions monitor tags with ancestor group tags.
func (t *Tree) MergeTags(m domain.Monitor) []string {
	set := map[string]struct{}{}
	var out []string
	add := func(tags []string) {
		for _, tag := range tags {
			if _, ok := set[tag]; ok {
				continue
			}
			set[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	add(m.Tags)
	id := m.PrimaryGroup
	for {
		g := t.Groups[id]
		if g == nil {
			break
		}
		add(g.Tags)
		if g.ParentID == nil {
			break
		}
		id = *g.ParentID
	}
	return out
}
