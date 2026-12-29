// Package netutil holds shared address helpers (IPv6-safe host:port).
package netutil

import (
	"net"
	"strconv"
	"strings"
)

// JoinHostPort appends defaultPort when hostOrAddr has no port.
// Bare IPv6 literals (e.g. 2001:db8::1) are wrapped in brackets.
func JoinHostPort(hostOrAddr, defaultPort string) string {
	hostOrAddr = strings.TrimSpace(hostOrAddr)
	if hostOrAddr == "" {
		return net.JoinHostPort("", defaultPort)
	}
	// Already host:port or [ipv6]:port
	if _, _, err := net.SplitHostPort(hostOrAddr); err == nil {
		return hostOrAddr
	}
	// Bracketed IPv6 without port
	if strings.HasPrefix(hostOrAddr, "[") && strings.HasSuffix(hostOrAddr, "]") {
		return hostOrAddr + ":" + defaultPort
	}
	// Looks like IPv6 (contains colons, not a hostname:port we already handled)
	if strings.Contains(hostOrAddr, ":") {
		return net.JoinHostPort(hostOrAddr, defaultPort)
	}
	return hostOrAddr + ":" + defaultPort
}

// HTTPURL adds http:// to a target that names no scheme.
func HTTPURL(target string) string {
	if strings.Contains(target, "://") {
		return target
	}
	return "http://" + target
}

// HostOf returns the host portion of an address that may include a port.
func HostOf(hostOrAddr string) string {
	hostOrAddr = strings.TrimSpace(hostOrAddr)
	if h, _, err := net.SplitHostPort(hostOrAddr); err == nil {
		return h
	}
	if strings.HasPrefix(hostOrAddr, "[") && strings.HasSuffix(hostOrAddr, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(hostOrAddr, "["), "]")
	}
	return hostOrAddr
}

// ParsePort returns port or defaultPort.
func ParsePort(hostOrAddr, defaultPort string) string {
	if _, p, err := net.SplitHostPort(JoinHostPort(hostOrAddr, defaultPort)); err == nil && p != "" {
		if _, err := strconv.Atoi(p); err == nil {
			return p
		}
	}
	return defaultPort
}
