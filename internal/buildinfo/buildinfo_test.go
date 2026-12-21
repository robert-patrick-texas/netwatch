package buildinfo

import (
	"net"
	"testing"
)

func TestDefaultsAreSafe(t *testing.T) {
	if Name == "" || Version == "" {
		t.Fatalf("Name %q, Version %q", Name, Version)
	}
	// The default listen address must be loopback: the API has no token at first.
	host, port, err := net.SplitHostPort(DefaultHTTPAddr)
	if err != nil || port == "" {
		t.Fatalf("DefaultHTTPAddr %q: %v", DefaultHTTPAddr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("DefaultHTTPAddr %q is not a loopback address", DefaultHTTPAddr)
	}
}
