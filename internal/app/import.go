package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"netwatch/internal/config"
	"netwatch/internal/domain"
	"netwatch/internal/store"
)

// importer applies an import document row by row. It keeps the groups and
// monitors as they are after each row, and a preview does the same but writes
// nothing. So a preview gives the answers that the import would give.
type importer struct {
	*Service
	preview  bool
	groups   []domain.Group
	monitors []importedMonitor
	results  []config.RowResult
}

type importedMonitor struct {
	key    string // config.MonitorKey
	id     domain.MonitorID
	groups []domain.GroupID
}

// errSkip is the reason why a row has nothing to do.
type errSkip string

func (e errSkip) Error() string { return string(e) }

// ImportConfig applies an import document: new groups first, then the monitors
// in their order, then the groups to delete, so that a group can lose its last
// monitor in the same document.
func (s *Service) ImportConfig(ctx context.Context, doc config.ImportDoc) ([]config.RowResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	im, err := s.newImporter(ctx, doc.Preview)
	if err != nil {
		return nil, err
	}
	var leave []config.ImportGroup
	for _, row := range doc.Groups {
		if row.Delete {
			leave = append(leave, row)
			continue
		}
		im.report("group", row.Name, "create", im.addGroup(ctx, row))
	}
	for _, row := range doc.Monitors {
		key := config.MonitorKey(row.Name, row.Type, row.Target)
		if row.Delete {
			im.report("monitor", key, "delete", im.deleteMonitor(ctx, key))
		} else {
			im.report("monitor", key, "create", im.addMonitor(ctx, key, row))
		}
	}
	// A group goes after the groups in it, in any order of the rows: try again
	// for as long as one more goes.
	for tried := -1; len(leave) > 0 && len(leave) != tried; {
		tried = len(leave)
		leave = slices.DeleteFunc(leave, func(row config.ImportGroup) bool {
			err := im.deleteGroup(ctx, row.Name)
			if errors.Is(err, store.ErrGroupInUse) {
				return false
			}
			im.report("group", row.Name, "delete", err)
			return true
		})
	}
	for _, row := range leave {
		im.report("group", row.Name, "delete", store.ErrGroupInUse)
	}
	return im.results, nil
}

func (s *Service) newImporter(ctx context.Context, preview bool) (*importer, error) {
	groups, err := s.groups(ctx)
	if err != nil {
		return nil, err
	}
	monitors, err := s.Store.ListMonitors(ctx)
	if err != nil {
		return nil, err
	}
	eps, err := s.Store.ListEndpoints(ctx)
	if err != nil {
		return nil, err
	}
	targets := map[domain.EndpointID]string{}
	for _, e := range eps {
		targets[e.ID] = e.Target
	}
	im := &importer{Service: s, preview: preview, groups: groups}
	for _, m := range monitors {
		im.keep(config.MonitorKey(m.Name, m.Type, targets[m.EndpointID]), m)
	}
	return im, nil
}

func (im *importer) keep(key string, m domain.Monitor) {
	im.monitors = append(im.monitors, importedMonitor{key, m.ID, append(m.DisplayGroups, m.PrimaryGroup)})
}

// report adds the result of one row: the action, or why it did not happen.
func (im *importer) report(kind, key, action string, err error) {
	r := config.RowResult{Kind: kind, Key: key, Action: action}
	if err != nil {
		r.Action, r.Message = "error", err.Error()
		if errors.As(err, new(errSkip)) {
			r.Action = "skip"
		}
	}
	im.results = append(im.results, r)
}

// groupNamed finds a group by its name. Names can repeat, and the document has
// no other way to say which group it means.
func (im *importer) groupNamed(name string) (domain.Group, error) {
	name = strings.TrimSpace(name)
	var found []domain.Group
	for _, g := range im.groups {
		if g.Name == name {
			found = append(found, g)
		}
	}
	switch len(found) {
	case 0:
		return domain.Group{}, fmt.Errorf("group %q %w", name, store.ErrNotFound)
	case 1:
		return found[0], nil
	}
	return domain.Group{}, fmt.Errorf("%d groups are called %q", len(found), name)
}

func (im *importer) addGroup(ctx context.Context, row config.ImportGroup) error {
	if _, err := im.groupNamed(row.Name); !errors.Is(err, store.ErrNotFound) {
		return errSkip("exists")
	}
	var parent domain.Group
	if row.Parent != "" {
		var err error
		if parent, err = im.groupNamed(row.Parent); err != nil {
			return fmt.Errorf("parent: %w", err)
		}
	}
	interval, err := config.ParseDuration(row.Interval)
	if err != nil {
		return err
	}
	g, after, err := buildGroup(row.Name, parent.ID, interval, nil, im.groups)
	if err != nil {
		return err
	}
	if !im.preview {
		if err := im.Store.UpsertGroup(ctx, g); err != nil {
			return err
		}
	}
	im.groups = after
	return nil
}

func (im *importer) deleteGroup(ctx context.Context, name string) error {
	g, err := im.groupNamed(name)
	if errors.Is(err, store.ErrNotFound) {
		return errSkip("no such group")
	}
	if err != nil {
		return err
	}
	if g.ID == rootOf(im.groups).ID {
		return ErrRootGroup
	}
	if slices.ContainsFunc(im.monitors, func(m importedMonitor) bool { return slices.Contains(m.groups, g.ID) }) ||
		slices.ContainsFunc(im.groups, func(o domain.Group) bool { return o.ParentID != nil && *o.ParentID == g.ID }) {
		return store.ErrGroupInUse
	}
	if !im.preview {
		if err := im.Store.DeleteGroup(ctx, g.ID); err != nil {
			return err
		}
	}
	im.groups = slices.DeleteFunc(im.groups, func(o domain.Group) bool { return o.ID == g.ID })
	return nil
}

func (im *importer) addMonitor(ctx context.Context, key string, row config.ImportMonitor) error {
	if slices.ContainsFunc(im.monitors, func(m importedMonitor) bool { return m.key == key }) {
		return errSkip("exists (idempotent)")
	}
	req := AddMonitorRequest{
		Name: row.Name, Type: row.Type, Target: row.Target, IPFamily: row.IPFamily, Params: row.Params, Tags: row.Tags,
		SpreadN: row.SpreadN, FailThreshold: row.FailThreshold, RecoverThreshold: row.RecoverThreshold,
	}
	var err error
	if row.Group != "" {
		g, err := im.groupNamed(row.Group)
		if err != nil {
			return err
		}
		req.GroupID = g.ID
	}
	if req.Interval, err = config.ParseDuration(row.Interval); err != nil {
		return err
	}
	if req.Timeout, err = config.ParseDuration(row.Timeout); err != nil {
		return err
	}
	n, err := im.buildMonitor(req, im.groups)
	if err != nil {
		return err
	}
	if !im.preview {
		if err := im.storeMonitor(ctx, n); err != nil {
			return err
		}
	}
	im.keep(key, n.monitor)
	return nil
}

func (im *importer) deleteMonitor(ctx context.Context, key string) error {
	var ids []domain.MonitorID
	for _, m := range im.monitors {
		if m.key == key {
			ids = append(ids, m.id)
		}
	}
	switch len(ids) {
	case 0:
		return errSkip("no such monitor")
	case 1:
	default:
		return fmt.Errorf("%d monitors have this name, type and target: delete the right one by its ID", len(ids))
	}
	if !im.preview {
		if err := im.Store.DeleteMonitor(ctx, ids[0]); err != nil {
			return err
		}
	}
	im.monitors = slices.DeleteFunc(im.monitors, func(m importedMonitor) bool { return m.id == ids[0] })
	return nil
}
