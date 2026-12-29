package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"netwatch/internal/backup"
	"netwatch/internal/buildinfo"
	"netwatch/internal/config"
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
	rest := args[1:]
	switch args[0] {
	case "help", "-h", "--help":
		help(stdout)
		return ExitOK
	case "version":
		fmt.Fprintf(stdout, "%s %s\n", buildinfo.Name, buildinfo.Version)
		return ExitOK
	case "status":
		return cmdStatus(rest)
	case "add":
		return cmdAdd(rest)
	case "show":
		return cmdShow(rest)
	case "edit":
		return cmdEdit(rest)
	case "delete":
		return cmdDelete(rest)
	case "check":
		return cmdCheck(rest)
	case "history":
		return cmdHistory(rest)
	case "avail", "availability":
		return cmdAvail(rest)
	case "buckets":
		return cmdBuckets(rest)
	case "pause", "resume":
		return cmdPost(rest, args[0])
	case "maint":
		return cmdMaint(rest)
	case "group":
		return cmdGroup(rest)
	case "health":
		return passOn(http.MethodGet, "health", nil)
	case "token":
		return cmdToken(rest)
	case "import":
		return cmdImport(rest)
	case "status-page":
		return cmdStatusPage(rest)
	case "backup":
		return cmdBackup(rest)
	case "restore":
		return cmdRestore(rest)
	case "update":
		return cmdUpdate(rest)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		help(stderr)
		return ExitUsage
	}
}

func help(w io.Writer) {
	fmt.Fprintf(w, `%[1]s: network availability monitor

Usage:
  %[1]s daemon [flags]     Run collector daemon (--pg-dsn, --spool-dir, --spool-capacity)
  %[1]s tui                Full-screen status (SSH-friendly)
  %[1]s status [--json]    List monitor status
  %[1]s add --type http|icmp|tcp|tls|dns|ssh --name N --target T [settings]
  %[1]s show <monitor-id> [--json]     Print the settings
  %[1]s edit <monitor-id> [settings]   Change only the settings given
  %[1]s delete <monitor-id> --yes      Delete the monitor with its history
  %[1]s check <monitor-id>
  %[1]s history <monitor-id> [--limit 20] [--json=false]
  %[1]s avail <monitor-id> [--window 24h]
  %[1]s buckets <monitor-id> [--kind 1m|15m] [--window 2h]
  %[1]s pause|resume <monitor-id>
  %[1]s maint <monitor-id> --for 1h | --clear
  %[1]s group list [--json]
  %[1]s group add --name N [--parent G] [--interval 1m] [--tags a,b]
  %[1]s group edit <group> [--name N] [--parent G] [--interval 1m] [--tags a,b]
  %[1]s group delete <group>
  %[1]s token create --name N --role viewer|operator|admin
  %[1]s import [--preview] [--json] <file.yaml|json>
  %[1]s status-page create --slug S --title T [--public] [--monitors id,id]
  %[1]s backup --data-dir DIR --out FILE.tgz
  %[1]s restore --data-dir DIR --from FILE.tgz [--force]
  %[1]s update [--check-only] [--apply] [--metadata-url URL]
  %[1]s health
  %[1]s version

Settings of a monitor:
  --name N, --target T
  --group G              The name or ID of a group
  --interval D           10s, 30s, 1m, 5m, 10m or 15m; 0 takes the group's
  --timeout D            At most the interval; 0 takes the default, 10s
  --spread-n N           Probes in each interval
  --fail-threshold N     Failures in a row before the monitor is down
  --recover-threshold N  Successes in a row before it is healthy again
  --ip-family F          any, ipv4 or ipv6
  --tags a,b             "" removes all
  --param KEY=VALUE      A parameter of the check; KEY= removes it. Can repeat
  --expect-status N      The same as --param expect_status=N

A group is given by its name or ID. For a group, --interval 0 takes the parent's,
and --parent "" makes it a top group.

Env: NETWATCH_URL (default http://%[2]s) can hold a path, as in https://example.com/netwatch;
     NETWATCH_TOKEN for Bearer auth;
     NETWATCH_SOCK=/path/netwatch.sock uses Unix socket (peer-cred admin)
`, buildinfo.Name, buildinfo.DefaultHTTPAddr)
}

// usage prints a one-line usage message and returns ExitUsage.
func usage(line string) int {
	fmt.Fprintf(stderr, "usage: %s %s\n", buildinfo.Name, line)
	return ExitUsage
}

// newFlags makes the flag set of a command.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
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

func cmdToken(args []string) int {
	const use = "token create --name N --role viewer|operator|admin"
	if len(args) < 1 || args[0] != "create" {
		return usage(use)
	}
	fs := newFlags("token create")
	name := fs.String("name", "", "token name")
	role := fs.String("role", "operator", "viewer|operator|admin")
	if err := fs.Parse(args[1:]); err != nil || *name == "" || fs.NArg() > 0 {
		return usage(use)
	}
	return passOn(http.MethodPost, "tokens", map[string]string{"name": *name, "role": *role})
}

func cmdImport(args []string) int {
	const use = "import [--preview] [--json] <file.yaml|json>"
	fs := newFlags("import")
	preview := fs.Bool("preview", false, "say what the import would do, and change nothing")
	asJSON := fs.Bool("json", false, "print the whole answer as JSON")
	files, err := parseArgs(fs, args)
	if err != nil {
		return usage(use)
	}
	if len(files) != 1 {
		fmt.Fprintln(stderr, "give one file to import")
		return usage(use)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		return fail(err)
	}
	path := "import"
	if *preview {
		path += "?preview=1"
	}
	b, err := sendWithin(slowWait, http.MethodPost, path, raw)
	if err != nil {
		return fail(err)
	}
	var rep struct {
		Results []config.RowResult `json:"results"`
	}
	if err := decode(b, &rep); err != nil {
		return fail(err)
	}
	if *asJSON {
		fmt.Fprintln(stdout, string(b))
	}
	// The daemon answers 200 even when some rows fail, so count them here.
	failed := 0
	for _, r := range rep.Results {
		if r.Action == "error" {
			failed++
		}
		if !*asJSON {
			fmt.Fprintln(stdout, strings.TrimSpace(fmt.Sprintf("%-6s  %-7s  %s  %s", r.Action, r.Kind, r.Key, r.Message)))
		}
	}
	if *preview && !*asJSON {
		fmt.Fprintln(stdout, "This was a preview: nothing is changed.")
	}
	if failed > 0 {
		return fail(fmt.Errorf("%d of %d rows failed", failed, len(rep.Results)))
	}
	return ExitOK
}

func cmdStatusPage(args []string) int {
	const use = "status-page create --slug S --title T [--public] [--monitors id,id]"
	if len(args) < 1 || args[0] != "create" {
		return usage(use)
	}
	fs := newFlags("status-page create")
	slug := fs.String("slug", "", "url slug")
	title := fs.String("title", "", "title")
	pub := fs.Bool("public", false, "publish publicly")
	mons := fs.String("monitors", "", "comma-separated monitor ids")
	if err := fs.Parse(args[1:]); err != nil || *slug == "" || *title == "" || fs.NArg() > 0 {
		return usage(use)
	}
	var ids []string
	if *mons != "" {
		ids = strings.Split(*mons, ",")
	}
	return passOn(http.MethodPost, "status-pages", map[string]any{
		"slug": *slug, "title": *title, "public": *pub, "monitor_ids": ids,
	})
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
