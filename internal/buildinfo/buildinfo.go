// Package buildinfo holds the name and the version.
// Name matches the Makefile's BINARY.
package buildinfo

// Name is the product's name, and the binary's.
const Name = "netwatch"

// Version is set at link time from the VERSION file, through
// -ldflags "-X netwatch/internal/buildinfo.Version=...". A plain go build says dev.
var Version = "dev"

// DefaultHTTPAddr is the loopback API/UI listen address.
const DefaultHTTPAddr = "127.0.0.1:19850"
