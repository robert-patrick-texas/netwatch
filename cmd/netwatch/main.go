package main

import (
	"fmt"
	"os"

	"netwatch/internal/buildinfo"
	"netwatch/internal/cli"
	"netwatch/internal/daemon"
	"netwatch/internal/tui"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run sends "daemon" and "tui" to their packages and every other command
// to the CLI. It returns the exit code.
func run(args []string) int {
	if len(args) == 0 {
		return cli.Run(args)
	}
	switch args[0] {
	case "daemon":
		return daemon.Run(args[1:])
	case "tui":
		base := os.Getenv("NETWATCH_URL")
		if base == "" {
			base = "http://" + buildinfo.DefaultHTTPAddr
		}
		if err := tui.Run(base); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	default:
		return cli.Run(args)
	}
}
