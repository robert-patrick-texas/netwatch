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
