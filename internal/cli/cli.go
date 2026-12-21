package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/backup"
	"netwatch/internal/buildinfo"
	"netwatch/internal/domain"
	"netwatch/internal/update"
)

// stdout and stderr are where commands write; tests replace them.
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
)

// Exit codes (stable).
const (
	ExitOK          = 0
	ExitUsage       = 2
	ExitUnavailable = 3
	ExitFailed      = 4
)

// Run is the CLI entry when argv[1] is not "daemon" or "tui".
func Run(args []string) int {
	if len(args) == 0 {
		help(stderr)
		return ExitUsage
	}
	base := apiBase(envOr("NETWATCH_URL", "http://"+buildinfo.DefaultHTTPAddr))
	switch args[0] {
	case "help", "-h", "--help":
		help(stdout)
		return ExitOK
	case "version":
		fmt.Fprintf(stdout, "%s %s\n", buildinfo.Name, buildinfo.Version)
		return ExitOK
	case "status":
		return cmdStatus(base, args[1:])
	case "add":
		return cmdAdd(base, args[1:])
	case "check":
		return cmdCheck(base, args[1:])
	case "history":
		return cmdHistory(base, args[1:])
	case "avail", "availability":
		return cmdAvail(base, args[1:])
	case "buckets":
		return cmdBuckets(base, args[1:])
	case "pause":
		return cmdPost(base, args[1:], "pause")
	case "resume":
		return cmdPost(base, args[1:], "resume")
	case "maint":
		return cmdMaint(base, args[1:])
	case "health":
		return cmdHealth(base)
	case "token":
		return cmdToken(base, args[1:])
	case "import":
		return cmdImport(base, args[1:])
	case "status-page":
		return cmdStatusPage(base, args[1:])
	case "backup":
		return cmdBackup(args[1:])
	case "restore":
		return cmdRestore(args[1:])
	case "update":
		return cmdUpdate(args[1:])
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		help(stderr)
		return ExitUsage
	}
}

func help(w io.Writer) {
	fmt.Fprintf(w, `%s — network availability monitor

Usage:
  %s daemon [flags]     Run collector daemon (--pg-dsn, --spool-dir, --spool-capacity)
  %s tui                Full-screen status (SSH-friendly)
  %s status [--json]    List monitor status
  %s add --name N --type http|icmp|tcp|tls|dns|ssh --target T [--interval 1m] [--spread-n N]
  %s check <monitor-id>
  %s history <monitor-id> [--limit 20] [--json=false]
  %s avail <monitor-id> [--window 24h]
  %s buckets <monitor-id> [--kind 1m|15m] [--window 2h]
  %s pause|resume <monitor-id>
  %s maint <monitor-id> --for 1h | --clear
  %s token create --name N --role viewer|operator|admin
  %s import [--preview] <file.yaml|json>
  %s status-page create --slug S --title T --public --monitors id,id
  %s backup --data-dir DIR --out FILE.tgz
  %s restore --data-dir DIR --from FILE.tgz [--force]
  %s update [--check-only] [--apply] [--metadata-url URL]
  %s health
  %s version

Env: NETWATCH_URL (default http://%s); NETWATCH_TOKEN for Bearer auth;
     NETWATCH_SOCK=/path/netwatch.sock uses Unix socket (peer-cred admin)
`, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.Name, buildinfo.DefaultHTTPAddr)
}

// usage prints a one-line usage message and returns ExitUsage.
func usage(line string) int {
	fmt.Fprintf(stderr, "usage: %s %s\n", buildinfo.Name, line)
	return ExitUsage
}

// unavailable reports a failed request to the daemon and returns ExitUnavailable.
func unavailable(err error) int {
	fmt.Fprintf(stderr, "cannot reach the daemon: %v\n(set NETWATCH_URL or NETWATCH_SOCK)\n", err)
	return ExitUnavailable
}

// parseArgs parses flags that come before or after the operands, as the
// help text shows them ("avail <monitor-id> --window 1h"). Go's flag
// package alone stops at the first operand and would ignore the rest.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var operands []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return operands, nil
		}
		operands = append(operands, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// monitorURL builds an API URL under /api/v1/monitors/<id>, with the id escaped.
func monitorURL(base, id, rest string) string {
	u := strings.TrimRight(base, "/") + "/api/v1/monitors/" + url.PathEscape(id)
	if rest != "" {
		u += "/" + rest
	}
	return u
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func client() *http.Client {
	if sock := os.Getenv("NETWATCH_SOCK"); sock != "" {
		return &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sock)
				},
			},
		}
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func apiBase(base string) string {
	if os.Getenv("NETWATCH_SOCK") != "" {
		return "http://netwatch.sock"
	}
	return base
}

func doReq(method, u, body string) (*http.Response, error) {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		return nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := os.Getenv("NETWATCH_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client().Do(req)
	hintAuth(resp)
	return resp, err
}

// hintAuth tells the user how to authenticate when the daemon answers 401.
func hintAuth(resp *http.Response) {
	if resp != nil && resp.StatusCode == http.StatusUnauthorized {
		fmt.Fprintln(stderr, "unauthorized: set NETWATCH_TOKEN, or set NETWATCH_SOCK and run as the daemon's user")
	}
}

func cmdHealth(base string) int {
	resp, err := doReq(http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/health", "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdToken(base string, args []string) int {
	const use = "token create --name N --role viewer|operator|admin"
	if len(args) < 1 || args[0] != "create" {
		return usage(use)
	}
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	name := fs.String("name", "", "token name")
	role := fs.String("role", "operator", "viewer|operator|admin")
	fs.SetOutput(stderr)
	if err := fs.Parse(args[1:]); err != nil || *name == "" || fs.NArg() > 0 {
		return usage(use)
	}
	body, _ := json.Marshal(map[string]string{"name": *name, "role": *role})
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/tokens", string(body))
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdImport(base string, args []string) int {
	const use = "import [--preview] <file.yaml|json>"
	preview := false
	var file string
	for _, a := range args {
		switch {
		case a == "--preview" || a == "-preview":
			preview = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "unknown flag %s\n", a)
			return usage(use)
		case file != "":
			fmt.Fprintln(stderr, "only one file can be imported at a time")
			return usage(use)
		default:
			file = a
		}
	}
	if file == "" {
		return usage(use)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailed
	}
	u := strings.TrimRight(base, "/") + "/api/v1/import"
	if preview {
		u += "?preview=1"
	}
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(string(raw)))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailed
	}
	req.Header.Set("Content-Type", "application/yaml")
	if tok := os.Getenv("NETWATCH_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client().Do(req)
	if err != nil {
		return unavailable(err)
	}
	hintAuth(resp)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	fmt.Fprintln(stdout, strings.TrimSpace(string(b)))
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	// The daemon answers 200 even when some rows fail, so count them here.
	var rep struct {
		Results []struct {
			Action string `json:"action"`
		} `json:"results"`
	}
	_ = json.Unmarshal(b, &rep)
	failed := 0
	for _, r := range rep.Results {
		if r.Action == "error" {
			failed++
		}
	}
	if failed > 0 {
		fmt.Fprintf(stderr, "%d of %d rows failed\n", failed, len(rep.Results))
		return ExitFailed
	}
	return ExitOK
}

func cmdStatusPage(base string, args []string) int {
	const use = "status-page create --slug S --title T [--public] [--monitors id,id]"
	if len(args) < 1 || args[0] != "create" {
		return usage(use)
	}
	fs := flag.NewFlagSet("status-page create", flag.ContinueOnError)
	slug := fs.String("slug", "", "url slug")
	title := fs.String("title", "", "title")
	pub := fs.Bool("public", false, "publish publicly")
	mons := fs.String("monitors", "", "comma-separated monitor ids")
	fs.SetOutput(stderr)
	if err := fs.Parse(args[1:]); err != nil || *slug == "" || *title == "" || fs.NArg() > 0 {
		return usage(use)
	}
	var ids []string
	if *mons != "" {
		ids = strings.Split(*mons, ",")
	}
	body, _ := json.Marshal(map[string]any{
		"slug": *slug, "title": *title, "public": *pub, "monitor_ids": ids,
	})
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/status-pages", string(body))
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdStatus(base string, args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "JSON output")
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return usage("status [--json]")
	}
	resp, err := doReq(http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/status", "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		io.Copy(stderr, resp.Body)
		return ExitFailed
	}
	var rows []app.StatusRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailed
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rows)
		return ExitOK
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

func cmdAdd(base string, args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	name := fs.String("name", "", "monitor name")
	typ := fs.String("type", "http", "http|icmp|tcp|tls|dns|ssh")
	target := fs.String("target", "", "URL, host, or host:port")
	interval := fs.String("interval", "", "10s|30s|1m|5m|10m|15m")
	spreadN := fs.Int("spread-n", 1, "probes per interval (1=single, >1=spread)")
	expect := fs.Int("expect-status", 200, "expected HTTP status")
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "unexpected argument", fs.Arg(0))
		return ExitUsage
	}
	if *name == "" || *target == "" {
		fmt.Fprintln(stderr, "--name and --target required")
		return ExitUsage
	}
	if *spreadN < 1 {
		fmt.Fprintln(stderr, "--spread-n must be >= 1")
		return ExitUsage
	}
	req := app.AddMonitorRequest{
		Name: *name, Type: domain.CheckType(*typ), Target: *target,
		Params: map[string]string{}, SpreadN: *spreadN,
	}
	if *typ == "http" {
		req.Params["expect_status"] = fmt.Sprintf("%d", *expect)
	}
	if *interval != "" {
		d, err := time.ParseDuration(*interval)
		if err != nil || !domain.ValidInterval(d) {
			fmt.Fprintln(stderr, "invalid --interval")
			return ExitUsage
		}
		req.Interval = d
	}
	body, _ := json.Marshal(req)
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/monitors", string(body))
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		fmt.Fprintln(stderr, string(b))
		return ExitFailed
	}
	var m domain.Monitor
	if err := json.Unmarshal(b, &m); err != nil || m.ID == "" {
		fmt.Fprintf(stderr, "unexpected reply from the daemon: %s\n", strings.TrimSpace(string(b)))
		return ExitFailed
	}
	fmt.Fprintf(stdout, "created monitor %s\n", m.ID)
	// Run one check now. The monitor exists either way, so a failed check
	// is reported on stderr and the exit code stays ExitOK.
	cr, err := doReq(http.MethodPost, monitorURL(base, string(m.ID), "check"), "")
	if err != nil {
		fmt.Fprintf(stderr, "first check not run: %v\n", err)
		return ExitOK
	}
	defer cr.Body.Close()
	cb, _ := io.ReadAll(cr.Body)
	if cr.StatusCode >= 400 {
		fmt.Fprintf(stderr, "first check failed: %s\n", strings.TrimSpace(string(cb)))
		return ExitOK
	}
	var obs domain.Observation
	_ = json.Unmarshal(cb, &obs)
	fmt.Fprintf(stdout, "observation %s outcome=%s rtt_ns=%v msg=%s\n", obs.ID, obs.Outcome, obs.RTTsNs, obs.Message)
	return ExitOK
}

func cmdCheck(base string, args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usage("check <monitor-id>")
	}
	resp, err := doReq(http.MethodPost, monitorURL(base, args[0], "check"), "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdHistory(base string, args []string) int {
	const use = "history <monitor-id> [--limit 20] [--json=false]"
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "max rows (the daemon returns the newest 50 at most)")
	asJSON := fs.Bool("json", true, "JSON output; --json=false prints a table")
	fs.SetOutput(stderr)
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage(use)
	}
	if *limit < 1 {
		fmt.Fprintln(stderr, "--limit must be >= 1")
		return usage(use)
	}
	resp, err := doReq(http.MethodGet, monitorURL(base, ops[0], ""), "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		fmt.Fprintln(stderr, strings.TrimSpace(string(b)))
		return ExitFailed
	}
	// Keep each row as the daemon sent it, so JSON output loses no field.
	var rows []json.RawMessage
	if err := json.Unmarshal(b, &rows); err != nil {
		fmt.Fprintf(stderr, "unexpected reply from the daemon: %v\n", err)
		return ExitFailed
	}
	if rows == nil {
		rows = []json.RawMessage{} // the daemon sends null for an unknown id
	}
	if len(rows) > *limit {
		rows = rows[:*limit]
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rows)
		return ExitOK
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "no observations")
		return ExitOK
	}
	for _, raw := range rows {
		var o domain.Observation
		_ = json.Unmarshal(raw, &o)
		fmt.Fprintf(stdout, "%s %-8s sent=%d ok=%d %s\n",
			o.StartedAt.UTC().Format(time.RFC3339), o.Outcome, o.Sent, o.OK, o.Message)
	}
	return ExitOK
}

func cmdAvail(base string, args []string) int {
	fs := flag.NewFlagSet("avail", flag.ContinueOnError)
	window := fs.String("window", "24h", "lookback window")
	fs.SetOutput(stderr)
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage("avail <monitor-id> [--window 24h]")
	}
	u := monitorURL(base, ops[0], "availability") + "?window=" + url.QueryEscape(*window)
	resp, err := doReq(http.MethodGet, u, "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdBuckets(base string, args []string) int {
	fs := flag.NewFlagSet("buckets", flag.ContinueOnError)
	kind := fs.String("kind", "1m", "1m|15m")
	window := fs.String("window", "2h", "lookback window")
	fs.SetOutput(stderr)
	ops, err := parseArgs(fs, args)
	if err != nil || len(ops) != 1 {
		return usage("buckets <monitor-id> [--kind 1m|15m] [--window 2h]")
	}
	q := url.Values{"kind": {*kind}, "window": {*window}}
	resp, err := doReq(http.MethodGet, monitorURL(base, ops[0], "buckets")+"?"+q.Encode(), "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdPost(base string, args []string, action string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usage(action + " <monitor-id>")
	}
	resp, err := doReq(http.MethodPost, monitorURL(base, args[0], action), "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdMaint(base string, args []string) int {
	// Allow flags before or after the monitor id (Go's flag package stops at first operand).
	var id string
	forDur := "1h"
	clear := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--clear" || a == "-clear":
			clear = true
		case a == "--for" && i+1 < len(args):
			i++
			forDur = args[i]
		case strings.HasPrefix(a, "--for="):
			forDur = strings.TrimPrefix(a, "--for=")
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "unknown flag %s\n", a)
			return ExitUsage
		default:
			if id == "" {
				id = a
			} else {
				fmt.Fprintln(stderr, "unexpected argument", a)
				return ExitUsage
			}
		}
	}
	if id == "" {
		return usage("maint <monitor-id> --for 1h | --clear")
	}
	// The daemon falls back to 1h on a bad duration, so check it here.
	if d, err := time.ParseDuration(forDur); err != nil || d <= 0 {
		fmt.Fprintf(stderr, "invalid --for %q: use a positive duration such as 30m or 2h\n", forDur)
		return ExitUsage
	}
	q := url.Values{"duration": {forDur}}
	if clear {
		q.Set("clear", "1")
	}
	resp, err := doReq(http.MethodPost, monitorURL(base, id, "maintenance")+"?"+q.Encode(), "")
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	io.Copy(stdout, resp.Body)
	fmt.Fprintln(stdout)
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdBackup(args []string) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "daemon data directory")
	out := fs.String("out", "", "output .tgz path")
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil || *dataDir == "" || *out == "" {
		fmt.Fprintln(stderr, "usage: netwatch backup --data-dir DIR --out FILE.tgz")
		return ExitUsage
	}
	if err := backup.Create(*dataDir, *out); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailed
	}
	fmt.Fprintln(stdout, *out)
	return ExitOK
}

func cmdRestore(args []string) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "destination data directory")
	from := fs.String("from", "", "backup .tgz")
	force := fs.Bool("force", false, "overwrite non-empty data-dir")
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil || *dataDir == "" || *from == "" {
		fmt.Fprintln(stderr, "usage: netwatch restore --data-dir DIR --from FILE.tgz [--force]")
		return ExitUsage
	}
	if err := backup.Restore(*from, *dataDir, *force); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailed
	}
	fmt.Fprintln(stdout, "restored to", *dataDir)
	return ExitOK
}

func cmdUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check-only", true, "only check for updates (default)")
	apply := fs.Bool("apply", false, "download and atomically replace this binary")
	meta := fs.String("metadata-url", "", "release metadata URL (default: GitHub latest)")
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return usage("update [--check-only] [--apply] [--metadata-url URL]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if *apply {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return ExitFailed
		}
		res, err := update.Apply(ctx, *meta, exe)
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return ExitFailed
		}
		return ExitOK
	}
	_ = checkOnly
	res, err := update.Check(ctx, *meta)
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUnavailable
	}
	return ExitOK
}
