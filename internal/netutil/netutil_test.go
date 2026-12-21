package netutil

import "testing"

func TestJoinHostPortCases(t *testing.T) {
	cases := map[string]string{
		"":                    ":443",
		"  example.com  ":     "example.com:443",
		"example.com:8443":    "example.com:8443",
		"192.0.2.1":           "192.0.2.1:443",
		"192.0.2.1:80":        "192.0.2.1:80",
		"[2001:db8::1]":       "[2001:db8::1]:443",
		"2001:db8::1":         "[2001:db8::1]:443",
		"[2001:db8::1]:10443": "[2001:db8::1]:10443",
	}
	for in, want := range cases {
		if got := JoinHostPort(in, "443"); got != want {
			t.Errorf("JoinHostPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"example.com":       "example.com",
		"example.com:22":    "example.com",
		" 192.0.2.1:53 ":    "192.0.2.1",
		"[2001:db8::1]":     "2001:db8::1",
		"[2001:db8::1]:443": "2001:db8::1",
		"2001:db8::1":       "2001:db8::1",
	}
	for in, want := range cases {
		if got := HostOf(in); got != want {
			t.Errorf("HostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePort(t *testing.T) {
	cases := map[string]string{
		"example.com":      "53",
		"example.com:5353": "5353",
		"example.com:dns":  "53", // a service name is not a port number
		"[2001:db8::1]:54": "54",
		"2001:db8::1":      "53",
	}
	for in, want := range cases {
		if got := ParsePort(in, "53"); got != want {
			t.Errorf("ParsePort(%q) = %q, want %q", in, got, want)
		}
	}
}
