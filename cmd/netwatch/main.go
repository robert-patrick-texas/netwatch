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
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(cli.Run(args))
	}
	switch args[0] {
	case "daemon":
		os.Exit(daemon.Run(args[1:]))
	case "tui":
		base := os.Getenv("NETWATCH_URL")
		if base == "" {
			base = "http://" + buildinfo.DefaultHTTPAddr
		}
		if err := tui.Run(base); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		os.Exit(cli.Run(args))
	}
}
