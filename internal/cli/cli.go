package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/backup"
	"netwatch/internal/buildinfo"
	"netwatch/internal/domain"
	"netwatch/internal/update"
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
		return help(os.Stderr)
	}
	base := apiBase(envOr("NETWATCH_URL", "http://"+buildinfo.DefaultHTTPAddr))
	switch args[0] {
	case "help", "-h", "--help":
		return help(os.Stdout)
	case "version":
		fmt.Printf("%s %s\n", buildinfo.Name, buildinfo.Version)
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
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		return help(os.Stderr)
	}
}

func help(w io.Writer) int {
	fmt.Fprintf(w, `%s — network availability monitor

Usage:
  %s daemon [flags]     Run collector daemon (--pg-dsn, --spool-dir, --spool-capacity)
  %s tui                Full-screen status (SSH-friendly)
  %s status [--json]    List monitor status
  %s add --name N --type http|icmp|tcp|tls|dns|ssh --target T [--interval 1m] [--spread-n N]
  %s check <monitor-id>
  %s history <monitor-id> [--limit 20] [--json]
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
	return ExitUsage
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

func doReq(method, url, body string) (*http.Response, error) {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := os.Getenv("NETWATCH_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return client().Do(req)
}

func cmdHealth(base string) int {
	resp, err := doReq(http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/health", "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdToken(base string, args []string) int {
	if len(args) < 1 || args[0] != "create" {
		return ExitUsage
	}
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	name := fs.String("name", "", "token name")
	role := fs.String("role", "operator", "viewer|operator|admin")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args[1:]); err != nil || *name == "" {
		return ExitUsage
	}
	body, _ := json.Marshal(map[string]string{"name": *name, "role": *role})
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/tokens", string(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdImport(base string, args []string) int {
	preview := false
	var file string
	for _, a := range args {
		if a == "--preview" {
			preview = true
			continue
		}
		if !strings.HasPrefix(a, "-") {
			file = a
		}
	}
	if file == "" {
		return ExitUsage
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitFailed
	}
	url := strings.TrimRight(base, "/") + "/api/v1/import"
	if preview {
		url += "?preview=1"
	}
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(string(raw)))
	if err != nil {
		return ExitFailed
	}
	req.Header.Set("Content-Type", "application/yaml")
	if tok := os.Getenv("NETWATCH_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client().Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdStatusPage(base string, args []string) int {
	if len(args) < 1 || args[0] != "create" {
		return ExitUsage
	}
	fs := flag.NewFlagSet("status-page create", flag.ContinueOnError)
	slug := fs.String("slug", "", "url slug")
	title := fs.String("title", "", "title")
	pub := fs.Bool("public", false, "publish publicly")
	mons := fs.String("monitors", "", "comma-separated monitor ids")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args[1:]); err != nil || *slug == "" || *title == "" {
		return ExitUsage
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
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdStatus(base string, args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "JSON output")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	resp, err := doReq(http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/status", "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		io.Copy(os.Stderr, resp.Body)
		return ExitFailed
	}
	var rows []app.StatusRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitFailed
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rows)
		return ExitOK
	}
	if len(rows) == 0 {
		fmt.Println("no monitors")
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
		fmt.Printf("%-8s %-20s %-6s %-28s %-8s rtt=%-8s src=%-12s %s%s\n",
			r.MonitorID, trunc(r.Name, 20), r.Type, trunc(r.Target, 28), r.State, rtt, r.IntervalSource, col, flags)
	}
	return ExitOK
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func cmdAdd(base string, args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	name := fs.String("name", "", "monitor name")
	typ := fs.String("type", "http", "http|icmp|tcp|tls|dns|ssh")
	target := fs.String("target", "", "URL, host, or host:port")
	interval := fs.String("interval", "", "10s|30s|1m|5m|10m|15m")
	spreadN := fs.Int("spread-n", 1, "probes per interval (1=single, >1=spread)")
	expect := fs.Int("expect-status", 200, "expected HTTP status")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if *name == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "--name and --target required")
		return ExitUsage
	}
	if *spreadN < 1 {
		fmt.Fprintln(os.Stderr, "--spread-n must be >= 1")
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
			fmt.Fprintln(os.Stderr, "invalid --interval")
			return ExitUsage
		}
		req.Interval = d
	}
	body, _ := json.Marshal(req)
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/monitors", string(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		fmt.Fprintln(os.Stderr, string(b))
		return ExitFailed
	}
	var m domain.Monitor
	_ = json.Unmarshal(b, &m)
	fmt.Printf("created monitor %s\n", m.ID)
	// Immediate check
	cr, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/monitors/"+string(m.ID)+"/check", "")
	if err == nil {
		defer cr.Body.Close()
		var obs domain.Observation
		_ = json.NewDecoder(cr.Body).Decode(&obs)
		fmt.Printf("observation %s outcome=%s rtt_ns=%v msg=%s\n", obs.ID, obs.Outcome, obs.RTTsNs, obs.Message)
	}
	return ExitOK
}

func cmdCheck(base string, args []string) int {
	if len(args) < 1 {
		return ExitUsage
	}
	id := args[0]
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/monitors/"+id+"/check", "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdHistory(base string, args []string) int {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "max rows")
	asJSON := fs.Bool("json", true, "JSON output")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		return ExitUsage
	}
	id := fs.Arg(0)
	_ = limit
	resp, err := doReq(http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/monitors/"+id, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	if !*asJSON {
		io.Copy(os.Stdout, resp.Body)
		return ExitOK
	}
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	return ExitOK
}

func cmdAvail(base string, args []string) int {
	fs := flag.NewFlagSet("avail", flag.ContinueOnError)
	window := fs.String("window", "24h", "lookback window")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		return ExitUsage
	}
	id := fs.Arg(0)
	url := fmt.Sprintf("%s/api/v1/monitors/%s/availability?window=%s", strings.TrimRight(base, "/"), id, *window)
	resp, err := doReq(http.MethodGet, url, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdBuckets(base string, args []string) int {
	fs := flag.NewFlagSet("buckets", flag.ContinueOnError)
	kind := fs.String("kind", "1m", "1m|15m")
	window := fs.String("window", "2h", "lookback window")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		return ExitUsage
	}
	id := fs.Arg(0)
	url := fmt.Sprintf("%s/api/v1/monitors/%s/buckets?kind=%s&window=%s", strings.TrimRight(base, "/"), id, *kind, *window)
	resp, err := doReq(http.MethodGet, url, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdPost(base string, args []string, action string) int {
	if len(args) < 1 {
		return ExitUsage
	}
	resp, err := doReq(http.MethodPost, strings.TrimRight(base, "/")+"/api/v1/monitors/"+args[0]+"/"+action, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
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
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			return ExitUsage
		default:
			if id == "" {
				id = a
			} else {
				fmt.Fprintln(os.Stderr, "unexpected argument", a)
				return ExitUsage
			}
		}
	}
	if id == "" {
		return ExitUsage
	}
	url := strings.TrimRight(base, "/") + "/api/v1/monitors/" + id + "/maintenance?duration=" + forDur
	if clear {
		url += "&clear=1"
	}
	resp, err := doReq(http.MethodPost, url, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitUnavailable
	}
	defer resp.Body.Close()
	io.Copy(os.Stdout, resp.Body)
	fmt.Println()
	if resp.StatusCode >= 400 {
		return ExitFailed
	}
	return ExitOK
}

func cmdBackup(args []string) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "daemon data directory")
	out := fs.String("out", "", "output .tgz path")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil || *dataDir == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "usage: netwatch backup --data-dir DIR --out FILE.tgz")
		return ExitUsage
	}
	if err := backup.Create(*dataDir, *out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitFailed
	}
	fmt.Println(*out)
	return ExitOK
}

func cmdRestore(args []string) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "destination data directory")
	from := fs.String("from", "", "backup .tgz")
	force := fs.Bool("force", false, "overwrite non-empty data-dir")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil || *dataDir == "" || *from == "" {
		fmt.Fprintln(os.Stderr, "usage: netwatch restore --data-dir DIR --from FILE.tgz [--force]")
		return ExitUsage
	}
	if err := backup.Restore(*from, *dataDir, *force); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitFailed
	}
	fmt.Println("restored to", *dataDir)
	return ExitOK
}

func cmdUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check-only", true, "only check for updates (default)")
	apply := fs.Bool("apply", false, "download and atomically replace this binary")
	meta := fs.String("metadata-url", "", "release metadata URL (default: GitHub latest)")
	fs.SetOutput(os.Stderr)
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if *apply {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return ExitFailed
		}
		res, err := update.Apply(ctx, *meta, exe)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return ExitFailed
		}
		return ExitOK
	}
	_ = checkOnly
	res, err := update.Check(ctx, *meta)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	if err != nil {
		return ExitUnavailable
	}
	return ExitOK
}

// WaitHTTP waits until the daemon HTTP port accepts connections.
func WaitHTTP(addr string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return context.DeadlineExceeded
}
