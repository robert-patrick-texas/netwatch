package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/domain"
)

func listGroups() (groups []domain.Group, err error) {
	err = get("groups", &groups)
	return groups, err
}

// findGroup finds a group by its ID, or by a name that only one group has.
func findGroup(groups []domain.Group, ref string) (domain.Group, error) {
	var named []domain.Group
	for _, g := range groups {
		if string(g.ID) == ref {
			return g, nil
		}
		if g.Name == ref {
			named = append(named, g)
		}
	}
	switch len(named) {
	case 0:
		return domain.Group{}, fmt.Errorf("no group has the name or ID %q", ref)
	case 1:
		return named[0], nil
	}
	return domain.Group{}, fmt.Errorf("%d groups are called %q: give the ID", len(named), ref)
}

func cmdGroup(args []string) int {
	const use = "group list | add | edit | delete"
	if len(args) == 0 {
		return usage(use)
	}
	switch rest := args[1:]; args[0] {
	case "list":
		return cmdGroupList(rest)
	case "add":
		return cmdGroupSet(rest, "group add --name N [--parent G] [--interval 1m] [--tags a,b]", 0)
	case "edit":
		return cmdGroupSet(rest, "group edit <group> [--name N] [--parent G] [--interval 1m] [--tags a,b]", 1)
	case "delete":
		return cmdGroupDelete(rest)
	}
	return usage(use)
}

func cmdGroupList(args []string) int {
	fs := newFlags("group list")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return usage("group list [--json]")
	}
	groups, err := listGroups()
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		return printJSON(groups)
	}
	names := map[domain.GroupID]string{}
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	for _, g := range groups {
		parent := "—"
		if g.ParentID != nil {
			parent = names[*g.ParentID]
		}
		fmt.Fprintln(stdout, strings.TrimRight(fmt.Sprintf("%-32s %-20s parent=%-20s interval=%-8s %s", g.ID, g.Name, parent,
			durationText(time.Duration(g.IntervalNs), "inherit"), strings.Join(g.Tags, ",")), " "))
	}
	return ExitOK
}

// cmdGroupSet adds a group, or edits the one that the operand names.
func cmdGroupSet(args []string, use string, operands int) int {
	var (
		p        app.GroupPatch
		parent   *string
		interval *time.Duration
	)
	fs := newFlags("group")
	fs.Func("name", "group name", textFlag(&p.Name))
	fs.Func("parent", "name or ID of the parent group; \"\" for none", textFlag(&parent))
	fs.Func("interval", "10s|30s|1m|5m|10m|15m; 0 takes the parent's", intervalFlag(&interval))
	fs.Func("tags", "comma-separated; \"\" removes all", tagsFlag(&p.Tags))
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != operands || fs.NFlag() == 0 || (operands == 0 && p.Name == nil) {
		return usage(use)
	}
	groups, err := listGroups()
	if err != nil {
		return fail(err)
	}
	if interval != nil {
		p.Interval = new(interval.String())
	}
	if parent != nil {
		var g domain.Group // no parent
		if *parent != "" {
			if g, err = findGroup(groups, *parent); err != nil {
				return fail(err)
			}
		}
		p.ParentID = &g.ID
	}
	method, path, done := http.MethodPost, "groups", "created"
	if operands == 1 {
		g, err := findGroup(groups, ops[0])
		if err != nil {
			return fail(err)
		}
		method, path, done = http.MethodPatch, groupPath(g), "changed"
	}
	var g domain.Group
	b, err := send(method, path, p)
	if err == nil {
		err = decode(b, &g)
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "%s group %s %q\n", done, g.ID, g.Name)
	return ExitOK
}

func groupPath(g domain.Group) string { return "groups/" + url.PathEscape(string(g.ID)) }

func cmdGroupDelete(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usage("group delete <group>")
	}
	groups, err := listGroups()
	if err != nil {
		return fail(err)
	}
	g, err := findGroup(groups, args[0])
	if err != nil {
		return fail(err)
	}
	if _, err := send(http.MethodDelete, groupPath(g), nil); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "deleted group %s %q\n", g.ID, g.Name)
	return ExitOK
}
