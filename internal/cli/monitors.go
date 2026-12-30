package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/buildinfo"
	"netwatch/internal/config"
	"netwatch/internal/domain"
)

func cmdStatus(args []string) int {
	fs := newFlags("status")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return usage("status [--json]")
	}
	var rows []app.StatusRow
	if err := get("status", &rows); err != nil {
		return fail(err)
	}
	if *asJSON {
		return printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "no monitors")
		return ExitOK
	}
	for _, r := range rows {
		col := "collector=ok"
		if r.CollectorDegraded {
			col = "collector=DEGRADED"
		}
		flags := ""
		if r.Paused {
			flags += " paused"
		}
		if r.Maintenance {
			flags += " maint"
		}
		rtt := "—"
		if r.LastRTTNs > 0 {
			rtt = fmt.Sprintf("%.1fms", float64(r.LastRTTNs)/1e6)
		}
		fmt.Fprintf(stdout, "%-8s %-20s %-6s %-28s %-8s rtt=%-8s src=%-12s %s%s\n",
			r.MonitorID, trunc(r.Name, 20), r.Type, trunc(r.Target, 28), r.State, rtt, r.IntervalSource, col, flags)
	}
	return ExitOK
}

// trunc cuts s to n characters (runes, not bytes) and marks the cut with "…".
func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// monitorFlags are the settings that add and edit take. A flag that is given
// goes in patch, and the rest of patch stays nil.
type monitorFlags struct {
	*flag.FlagSet
	patch  app.MonitorPatch
	group  *string           // a name or an ID
	params map[string]string // "" removes the parameter
}

func newMonitorFlags(name string) *monitorFlags {
	f := &monitorFlags{FlagSet: newFlags(name), params: map[string]string{}}
	f.Func("name", "monitor name", textFlag(&f.patch.Name))
	f.Func("target", "URL, host, or host:port", textFlag(&f.patch.Target))
	f.Func("group", "name or ID of the group", textFlag(&f.group))
	f.Func("interval", "10s|30s|1m|5m|10m|15m; 0 takes the group's", intervalFlag(&f.patch.Interval))
	f.Func("timeout", "at most the interval; 0 takes the default", durationFlag(&f.patch.Timeout))
	f.Func("spread-n", "probes per interval (1=single, >1=spread); 0 takes the default", countFlag(&f.patch.SpreadN, 0))
	f.Func("fail-threshold", "failures in a row before down; 0 takes the default", countFlag(&f.patch.FailThreshold, 0))
	f.Func("recover-threshold", "successes in a row before healthy; 0 takes the default", countFlag(&f.patch.RecoverThreshold, 0))
	f.Func("ip-family", "any|ipv4|ipv6", textFlag(&f.patch.IPFamily))
	f.Func("tags", "comma-separated; \"\" removes all", tagsFlag(&f.patch.Tags))
	f.Func("param", "KEY=VALUE, a parameter of the check; KEY= removes it; can repeat", func(v string) error {
		key, value, ok := strings.Cut(v, "=")
		if !ok || key == "" {
			return errors.New("use KEY=VALUE")
		}
		f.params[key] = value
		return nil
	})
	f.Func("expect-status", "expected HTTP status", func(v string) error {
		f.params["expect_status"] = v
		return countFlag(new(*int), 1)(v)
	})
	return f
}

// finish fills in what needs the daemon: the ID of the group, and the
// parameters that the monitor keeps from stored.
func (f *monitorFlags) finish(stored func() (map[string]string, error)) error {
	if f.group != nil {
		groups, err := listGroups()
		if err != nil {
			return err
		}
		g, err := findGroup(groups, *f.group)
		if err != nil {
			return err
		}
		f.patch.GroupID = &g.ID
	}
	if len(f.params) == 0 {
		return nil
	}
	params, err := stored()
	if err != nil {
		return err
	}
	maps.Copy(params, f.params)
	maps.DeleteFunc(params, func(_, v string) bool { return v == "" })
	f.patch.Params = &params
	return nil
}

// textFlag, countFlag, durationFlag, intervalFlag and tagsFlag read a flag into
// a field that is nil until the flag is given.
func textFlag[T ~string](dst **T) func(string) error {
	return func(v string) error {
		t := T(v)
		*dst = &t
		return nil
	}
}

func countFlag(dst **int, least int) func(string) error {
	return func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < least {
			return fmt.Errorf("use a whole number from %d", least)
		}
		*dst = &n
		return nil
	}
}

func durationFlag(dst **time.Duration) func(string) error {
	return func(v string) error {
		d, err := config.ParseDuration(v)
		*dst = &d
		return err
	}
}

func intervalFlag(dst **time.Duration) func(string) error {
	return func(v string) error {
		if err := durationFlag(dst)(v); err != nil {
			return err
		}
		return domain.CheckInterval(**dst)
	}
}

func tagsFlag(dst **[]string) func(string) error {
	return func(v string) error {
		tags := strings.Split(v, ",") // the daemon drops the empty ones
		*dst = &tags
		return nil
	}
}

func cmdAdd(args []string) int {
	const use = "add --type http|icmp|tcp|tls|dns|ssh|snmp --name N --target T [settings]"
	f := newMonitorFlags("add")
	typ := f.String("type", "http", "http|icmp|tcp|tls|dns|ssh|snmp")
	ops, err := parseArgs(f.FlagSet, args)
	if err != nil {
		return ExitUsage
	}
	if len(ops) > 0 {
		fmt.Fprintln(stderr, "unexpected argument", ops[0])
		return usage(use)
	}
	if f.patch.Name == nil || f.patch.Target == nil {
		fmt.Fprintln(stderr, "--name and --target required")
		return usage(use)
	}
	f.patch.Type = new(domain.CheckType(*typ))
	if err := f.finish(func() (map[string]string, error) { return map[string]string{}, nil }); err != nil {
		return fail(err)
	}
	var m domain.Monitor
	b, err := send(http.MethodPost, "monitors", f.patch)
	if err == nil {
		err = decode(b, &m)
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "created monitor %s\n", m.ID)
	if m.SpreadN > 1 {
		fmt.Fprintln(stderr, "the first check runs now, and takes up to one interval")
	}
	// Run one check now. The monitor exists either way, so a failed check
	// is reported on stderr and the exit code stays ExitOK.
	var obs domain.Observation
	b, err = checkNow(string(m.ID))
	if err == nil {
		err = decode(b, &obs)
	}
	if err != nil {
		fmt.Fprintf(stderr, "first check failed: %v\n", err)
		return ExitOK
	}
	fmt.Fprintf(stdout, "observation %s outcome=%s rtt_ns=%v msg=%s\n", obs.ID, obs.Outcome, obs.RTTsNs, domain.CleanMessage(obs.Message))
	return ExitOK
}

func cmdEdit(args []string) int {
	const use = "edit <monitor-id> [settings]"
	f := newMonitorFlags("edit")
	ops, err := parseArgs(f.FlagSet, args)
	if err != nil || len(ops) != 1 {
		return usage(use)
	}
	if f.NFlag() == 0 {
		fmt.Fprintln(stderr, "nothing to change: give at least one setting")
		return usage(use)
	}
	id := ops[0]
	// The daemon replaces all parameters at once, so send back those that stay.
	// It keeps a secret that comes back as "***".
	if err := f.finish(func() (map[string]string, error) {
		c, err := getConfig(id)
		return c.Params, err
	}); err != nil {
		return fail(err)
	}
	b, err := send(http.MethodPatch, monitorPath(id, ""), f.patch)
	if err != nil {
		return fail(err)
	}
	return printConfig(b)
}

func getConfig(id string) (c app.MonitorConfig, err error) {
	err = get(monitorPath(id, "/config"), &c)
	return c, err
}

func cmdShow(args []string) int {
	fs := newFlags("show")
	asJSON := fs.Bool("json", false, "JSON output")
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage("show <monitor-id> [--json]")
	}
	b, err := send(http.MethodGet, monitorPath(ops[0], "/config"), nil)
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		return printJSON(json.RawMessage(b))
	}
	return printConfig(b)
}

// printConfig prints a monitor's settings, one to a line.
func printConfig(answer []byte) int {
	var c app.MonitorConfig
	if err := decode(answer, &c); err != nil {
		return fail(err)
	}
	groups, err := listGroups()
	if err != nil {
		return fail(err)
	}
	group := string(c.GroupID)
	if i := slices.IndexFunc(groups, func(g domain.Group) bool { return g.ID == c.GroupID }); i >= 0 {
		group = groups[i].Name
	}
	var params []string
	for _, k := range slices.Sorted(maps.Keys(c.Params)) {
		params = append(params, k+"="+c.Params[k])
	}
	maintenance := "no"
	if c.MaintenanceUntil != nil {
		maintenance = "until " + c.MaintenanceUntil.Format(time.RFC3339)
	}
	paused := "no"
	if c.Paused {
		paused = "yes"
	}
	for _, line := range [][2]string{
		{"id", string(c.ID)}, {"name", c.Name}, {"type", string(c.Type)}, {"target", c.Target}, {"group", group},
		{"interval", durationText(c.Interval, "from the group")}, {"timeout", durationText(c.Timeout, "default")},
		{"spread-n", strconv.Itoa(c.SpreadN)}, {"fail-threshold", strconv.Itoa(c.FailThreshold)},
		{"recover-threshold", strconv.Itoa(c.RecoverThreshold)}, {"ip-family", string(c.IPFamily)},
		{"tags", strings.Join(c.Tags, ", ")}, {"params", strings.Join(params, "\n"+strings.Repeat(" ", 18))},
		{"paused", paused}, {"maintenance", maintenance},
	} {
		fmt.Fprintln(stdout, strings.TrimRight(fmt.Sprintf("%-17s %s", line[0], line[1]), " "))
	}
	return ExitOK
}

// durationText writes 1m, not 1m0s. zero is the text for 0.
func durationText(d time.Duration, zero string) string {
	if d == 0 {
		return zero
	}
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	return s
}

func cmdDelete(args []string) int {
	const use = "delete <monitor-id> --yes"
	fs := newFlags("delete")
	yes := fs.Bool("yes", false, "delete the monitor with its history")
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage(use)
	}
	id := ops[0]
	if !*yes {
		c, err := getConfig(id)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stderr, `This would delete the monitor %q (%s %s) and all its history:
its check results, latency history, incidents and past maintenance, and its place in status pages.
Nothing is deleted yet. To delete it: %s delete %s --yes
`, c.Name, c.Type, c.Target, buildinfo.Name, id)
		return ExitUsage
	}
	if _, err := send(http.MethodDelete, monitorPath(id, ""), nil); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "deleted monitor %s\n", id)
	return ExitOK
}

func cmdCheck(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usage("check <monitor-id>")
	}
	return printAnswer(checkNow(args[0]))
}

func checkNow(id string) ([]byte, error) {
	return sendWithin(slowWait, http.MethodPost, monitorPath(id, "/check"), nil)
}

func cmdHistory(args []string) int {
	const use = "history <monitor-id> [--limit 20] [--json=false]"
	fs := newFlags("history")
	limit := fs.Int("limit", 20, "max rows, from 1 to 1000")
	asJSON := fs.Bool("json", true, "JSON output; --json=false prints a table")
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage(use)
	}
	if *limit < 1 || *limit > 1000 {
		fmt.Fprintln(stderr, "--limit must be from 1 to 1000")
		return usage(use)
	}
	// Keep each row as the daemon sent it, so JSON output loses no field.
	rows := []json.RawMessage{}
	if err := get(monitorPath(ops[0], "?limit="+strconv.Itoa(*limit)), &rows); err != nil {
		return fail(err)
	}
	if *asJSON {
		return printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "no observations")
		return ExitOK
	}
	for _, raw := range rows {
		var o domain.Observation
		_ = json.Unmarshal(raw, &o)
		fmt.Fprintf(stdout, "%s %-8s sent=%d ok=%d %s\n",
			o.StartedAt.UTC().Format(time.RFC3339), o.Outcome, o.Sent, o.OK, domain.CleanMessage(o.Message)) // an old daemon stored it as it came
	}
	return ExitOK
}

func cmdAvail(args []string) int {
	fs := newFlags("avail")
	window := fs.String("window", "24h", "lookback window")
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage("avail <monitor-id> [--window 24h]")
	}
	return passOn(http.MethodGet, monitorPath(ops[0], "/availability?window="+url.QueryEscape(*window)), nil)
}

func cmdBuckets(args []string) int {
	fs := newFlags("buckets")
	kind := fs.String("kind", "1m", "1m|15m")
	window := fs.String("window", "2h", "lookback window")
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage("buckets <monitor-id> [--kind 1m|15m] [--window 2h]")
	}
	q := url.Values{"kind": {*kind}, "window": {*window}}
	return passOn(http.MethodGet, monitorPath(ops[0], "/buckets?"+q.Encode()), nil)
}

func cmdPost(args []string, action string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usage(action + " <monitor-id>")
	}
	return passOn(http.MethodPost, monitorPath(args[0], "/"+action), nil)
}

func cmdMaint(args []string) int {
	const use = "maint <monitor-id> --for 1h | --clear"
	fs := newFlags("maint")
	length := fs.Duration("for", time.Hour, "length of the maintenance, such as 30m or 2h")
	clear := fs.Bool("clear", false, "end the maintenance now")
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage(use)
	}
	if *length <= 0 {
		fmt.Fprintf(stderr, "invalid --for %s: use a positive duration such as 30m or 2h\n", *length)
		return usage(use)
	}
	q := url.Values{"duration": {durationText(*length, "")}}
	if *clear {
		q = url.Values{"clear": {"1"}}
	}
	return passOn(http.MethodPost, monitorPath(ops[0], "/maintenance?"+q.Encode()), nil)
}
