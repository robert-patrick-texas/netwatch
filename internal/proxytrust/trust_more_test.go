package proxytrust

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseCIDRs(t *testing.T) {
	nets, err := ParseCIDRs(" 192.0.2.1, 2001:db8::1 ,198.51.100.0/24,, ")
	if err != nil || len(nets) != 3 {
		t.Fatalf("%v %v", nets, err)
	}
	if nets[0].String() != "192.0.2.1/32" || nets[1].String() != "2001:db8::1/128" {
		t.Fatalf("bare IPs become host routes: %v", nets)
	}
	if nets, err := ParseCIDRs("  "); err != nil || nets != nil {
		t.Fatalf("empty: %v %v", nets, err)
	}
	for _, bad := range []string{"proxy.example.com", "300.1.1.1/24", "192.0.2.0/99"} {
		if _, err := ParseCIDRs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func run(tr *Trust, peer string, hdr map[string]string) (string, string) {
	var addr, scheme string
	h := tr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr, scheme = r.RemoteAddr, r.URL.Scheme
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = peer
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return addr, scheme
}

func TestForwardedHeadersOnlyFromTrustedPeers(t *testing.T) {
	nets, _ := ParseCIDRs("198.51.100.0/24")
	tr := &Trust{Nets: nets}
	xff := map[string]string{"X-Forwarded-For": "192.0.2.66, 203.0.113.9, 198.51.100.7", "X-Forwarded-Proto": "https"}

	if addr, scheme := run(tr, "203.0.113.50:1000", xff); addr != "203.0.113.50:1000" || scheme != "" {
		t.Fatalf("untrusted peer must not change the client: %s %s", addr, scheme)
	}
	if addr, scheme := run(tr, "198.51.100.1:1000", xff); addr != "203.0.113.9:0" || scheme != "https" {
		t.Fatalf("trusted chain: want the first untrusted hop from the right, got %s %s", addr, scheme)
	}
	if addr, _ := run(tr, "198.51.100.1", map[string]string{"X-Forwarded-For": "junk, 198.51.100.9"}); addr != "198.51.100.1" {
		t.Fatalf("all hops trusted or junk: keep the peer, got %s", addr)
	}
	if _, scheme := run(tr, "198.51.100.1:1", map[string]string{"X-Forwarded-Proto": "gopher"}); scheme != "" {
		t.Fatalf("unknown proto honored: %s", scheme)
	}
	var none *Trust
	if addr, _ := run(none, "203.0.113.50:1", xff); addr != "203.0.113.50:1" {
		t.Fatalf("nil trust: %s", addr)
	}
	if none.contains(nil) {
		t.Fatal("nil contains")
	}
}
