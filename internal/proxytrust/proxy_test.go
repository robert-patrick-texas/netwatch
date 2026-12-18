package proxytrust

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedForwarded(t *testing.T) {
	nets, err := ParseCIDRs("127.0.0.1/32,10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	tr := &Trust{Nets: nets}
	var saw string
	h := tr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw = r.RemoteAddr
	}))

	// Rightmost untrusted wins: skip trailing trusted proxies.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.2:9"
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if saw != "203.0.113.9:0" {
		t.Fatalf("got %q want client 203.0.113.9", saw)
	}

	// Spoof attempt: leftmost loopback must not become RemoteAddr.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "127.0.0.1:9"
	req2.Header.Set("X-Forwarded-For", "127.0.0.1, 203.0.113.50")
	saw = ""
	h.ServeHTTP(httptest.NewRecorder(), req2)
	if saw != "203.0.113.50:0" {
		t.Fatalf("spoof left-most loopback accepted: %q", saw)
	}

	// Untrusted peer: ignore header entirely.
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.RemoteAddr = "198.51.100.1:9"
	req3.Header.Set("X-Forwarded-For", "127.0.0.1")
	saw = ""
	h.ServeHTTP(httptest.NewRecorder(), req3)
	if saw != "198.51.100.1:9" {
		t.Fatalf("untrusted mutated: %q", saw)
	}
}
