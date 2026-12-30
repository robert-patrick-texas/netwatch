// Package buildinfo holds the name and the version.
// Name matches the Makefile's BINARY.
package buildinfo

import _ "embed"

// Name is the product's name, and the binary's.
const Name = "netwatch"

// Version is set at link time from the VERSION file, through
// -ldflags "-X netwatch/internal/buildinfo.Version=...". A plain go build says dev.
var Version = "dev"

// DefaultHTTPAddr is the loopback API/UI listen address.
const DefaultHTTPAddr = "127.0.0.1:19850"

// Licenses holds the license of netwatch and those of what is inside the
// executable. scripts/licenses.sh writes it.
//
//go:embed licenses.txt
var Licenses string
