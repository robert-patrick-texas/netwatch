package policy

import (
	"fmt"
	"time"

	"netwatch/internal/domain"
)

// Tree holds groups indexed by ID with parent links.
type Tree struct {
	Groups map[domain.GroupID]*domain.Group
}

// NewTree builds a tree and rejects cycles / missing parents.
func NewTree(groups []domain.Group) (*Tree, error) {
	t := &Tree{Groups: make(map[domain.GroupID]*domain.Group, len(groups))}
	for i := range groups {
		g := groups[i]
		if _, ok := t.Groups[g.ID]; ok {
			return nil, fmt.Errorf("duplicate group %s", g.ID)
		}
		cp := g
		t.Groups[g.ID] = &cp
	}
	for _, g := range t.Groups {
		if err := t.checkCycle(g.ID); err != nil {
			return nil, err
		}
		if g.ParentID != nil {
			if _, ok := t.Groups[*g.ParentID]; !ok {
				return nil, fmt.Errorf("group %s parent %s missing", g.ID, *g.ParentID)
			}
		}
	}
	return t, nil
}

func (t *Tree) checkCycle(id domain.GroupID) error {
	seen := map[domain.GroupID]bool{}
	for {
		if seen[id] {
			return fmt.Errorf("group cycle at %s", id)
		}
		seen[id] = true
		g := t.Groups[id]
		if g == nil || g.ParentID == nil {
			return nil
		}
		id = *g.ParentID
	}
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
