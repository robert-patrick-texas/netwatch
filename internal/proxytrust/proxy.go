// Package proxytrust honors X-Forwarded-* only from configured proxy CIDRs.
package proxytrust

import (
	"net"
	"net/http"
	"strings"
)

// Trust wraps a handler so RemoteAddr / scheme reflect forwarded headers
// only when the immediate peer is in one of the trusted CIDRs.
type Trust struct {
	Nets []*net.IPNet
}

// ParseCIDRs parses comma-separated CIDRs or bare IPs.
func ParseCIDRs(s string) ([]*net.IPNet, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var out []*net.IPNet
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !strings.Contains(p, "/") {
			ip := net.ParseIP(p)
			if ip == nil {
				return nil, &net.ParseError{Type: "IP address", Text: p}
			}
			if ip.To4() != nil {
				p += "/32"
			} else {
				p += "/128"
			}
		}
		_, n, err := net.ParseCIDR(p)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (t *Trust) trusted(r *http.Request) bool {
	if t == nil || len(t.Nets) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, n := range t.Nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Middleware applies trusted forwarded headers.
func (t *Trust) Middleware(next http.Handler) http.Handler {
	if t == nil || len(t.Nets) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t.trusted(r) {
			if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
				// Left-most is original client (common proxy convention).
				client := strings.TrimSpace(strings.Split(xff, ",")[0])
				if net.ParseIP(client) != nil {
					r.RemoteAddr = net.JoinHostPort(client, "0")
				}
			}
			if proto := r.Header.Get("X-Forwarded-Proto"); proto == "https" || proto == "http" {
				r.URL.Scheme = proto
			}
		}
		next.ServeHTTP(w, r)
	})
}
