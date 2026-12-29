package netutil

import "testing"

func TestJoinHostPortIPv6(t *testing.T) {
	got := JoinHostPort("2001:db8::1", "443")
	if got != "[2001:db8::1]:443" {
		t.Fatalf("got %q", got)
	}
	got = JoinHostPort("[2001:db8::1]:8443", "443")
	if got != "[2001:db8::1]:8443" {
		t.Fatalf("got %q", got)
	}
	got = JoinHostPort("example.com", "22")
	if got != "example.com:22" {
		t.Fatalf("got %q", got)
	}
	if HostOf("[2001:db8::1]:443") != "2001:db8::1" {
		t.Fatal(HostOf("[2001:db8::1]:443"))
	}
}

func TestHTTPURL(t *testing.T) {
	for in, want := range map[string]string{
		"example.com:8080/x": "http://example.com:8080/x", "https://example.com/": "https://example.com/", "ftp://example.com": "ftp://example.com",
	} {
		if got := HTTPURL(in); got != want {
			t.Errorf("HTTPURL(%q) = %q, want %q", in, got, want)
		}
	}
}
