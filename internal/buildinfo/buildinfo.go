// Package buildinfo holds the provisional binary name and version.
// Rename by changing Name and the Makefile BINARY variable together.
package buildinfo

// Name is the provisional binary / product name.
const Name = "netwatch"

// Version is set at link time via -ldflags "-X netwatch/internal/buildinfo.Version=...".
var Version = "0.4.0-m4"

// DefaultHTTPAddr is the loopback API/UI listen address.
const DefaultHTTPAddr = "127.0.0.1:19850"
