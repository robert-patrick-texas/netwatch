package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"netwatch/internal/config"
	"netwatch/internal/domain"
	"netwatch/internal/policy"
	"netwatch/internal/store"
)

// ErrRootGroup means that the root group was to be deleted.
var ErrRootGroup = errors.New("the root group cannot be deleted")

// groups returns every group. The root group is always one of them.
func (s *Service) groups(ctx context.Context) ([]domain.Group, error) {
	if _, err := s.EnsureRoot(ctx); err != nil {
		return nil, err
	}
	return s.Store.ListGroups(ctx)
}

// rootOf returns the group that EnsureRootGroup finds. groups holds one.
func rootOf(groups []domain.Group) domain.Group {
	return groups[slices.IndexFunc(groups, domain.Group.IsRoot)]
}

// GroupPatch names the settings to change. Nil means unchanged.
type GroupPatch struct {
	Name     *string         `json:"name,omitempty"`
	ParentID *domain.GroupID `json:"parent_id,omitempty"` // "": no parent
	Interval *string         `json:"interval,omitempty"`  // such as "30s"; "": the parent's
	Tags     *[]string       `json:"tags,omitempty"`
}

func (s *Service) CreateGroup(ctx context.Context, name string, parent domain.GroupID, interval time.Duration, tags ...string) (domain.Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups, err := s.groups(ctx)
	if err != nil {
		return domain.Group{}, err
	}
	g, _, err := buildGroup(name, parent, interval, tags, groups)
	if err != nil {
		return domain.Group{}, err
	}
	return g, s.Store.UpsertGroup(ctx, g)
}

// buildGroup makes a new group, or says what is wrong with it. It also returns
// the groups with the new one in them.
func buildGroup(name string, parent domain.GroupID, interval time.Duration, tags []string, groups []domain.Group) (domain.Group, []domain.Group, error) {
	g := domain.Group{ID: domain.GroupID(domain.NewID()), Name: name, IntervalNs: int64(interval), Tags: tags}
	setParent(&g, parent)
	after, err := checkGroup(&g, groups)
	return g, after, err
}

func setParent(g *domain.Group, parent domain.GroupID) {
	g.ParentID = nil
	if parent != "" {
		g.ParentID = &parent
	}
}

// EditGroup changes the settings that p names. The next check of each monitor in
// the group uses them.
func (s *Service) EditGroup(ctx context.Context, id domain.GroupID, p GroupPatch) (domain.Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups, err := s.groups(ctx)
	if err != nil {
		return domain.Group{}, err
	}
	i := slices.IndexFunc(groups, func(g domain.Group) bool { return g.ID == id })
	if i < 0 {
		return domain.Group{}, fmt.Errorf("group %w", store.ErrNotFound)
	}
	g := groups[i]
	set(&g.Name, p.Name)
	set(&g.Tags, p.Tags)
	if p.ParentID != nil {
		setParent(&g, *p.ParentID)
	}
	if p.Interval != nil {
		d, err := config.ParseDuration(*p.Interval)
		if err != nil {
			return g, err
		}
		g.IntervalNs = int64(d)
	}
	after, err := checkGroup(&g, groups)
	if err != nil {
		return g, err
	}
	monitors, err := s.Store.ListMonitors(ctx)
	if err != nil {
		return g, err
	}
	tree, _ := policy.TolerantTree(after)
	for _, m := range monitors {
		if err := checkTimeout(m, tree); err != nil {
			return g, err
		}
	}
	return g, s.Store.UpsertGroup(ctx, g)
}

// DeleteGroup removes an empty group.
func (s *Service) DeleteGroup(ctx context.Context, id domain.GroupID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups, err := s.groups(ctx)
	if err != nil {
		return err
	}
	if id == rootOf(groups).ID {
		return ErrRootGroup
	}
	return s.Store.DeleteGroup(ctx, id)
}

// checkGroup is the one validation of a group, for add, edit and import. It
// returns the groups with g in them.
func checkGroup(g *domain.Group, groups []domain.Group) ([]domain.Group, error) {
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return nil, domain.Invalidf("name is required")
	}
	if err := domain.CheckText("name", g.Name); err != nil {
		return nil, err
	}
	if err := domain.CheckInterval(time.Duration(g.IntervalNs)); err != nil {
		return nil, err
	}
	var err error
	if g.Tags, err = cleanTags(g.Tags); err != nil {
		return nil, err
	}

	after := slices.Clone(groups)
	if i := slices.IndexFunc(groups, func(o domain.Group) bool { return o.ID == g.ID }); i < 0 {
		after = append(after, *g)
	} else {
		after[i] = *g
	}
	switch isRoot := g.ID == rootOf(groups).ID; {
	case isRoot && !g.IsRoot():
		return nil, domain.Invalidf("the root group keeps its name and has no parent")
	case !isRoot && g.IsRoot():
		return nil, domain.Invalidf("the root group is called %q: use another name, or a parent", domain.RootGroup)
	}

	// Refuse a bad tree, but let an edit repair one of several bad groups.
	_, before := policy.TolerantTree(groups)
	if _, problems := policy.TolerantTree(after); len(problems) > 0 && len(problems) >= len(before) {
		return nil, domain.Invalidf("%s", strings.Join(problems, "; "))
	}
	return after, nil
}
