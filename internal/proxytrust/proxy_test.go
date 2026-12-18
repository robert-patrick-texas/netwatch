package proxytrust

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedForwarded(t *testing.T) {
	nets, err := ParseCIDRs("127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	tr := &Trust{Nets: nets}
	var saw string
	h := tr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw = r.RemoteAddr
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:9"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if saw != "203.0.113.9:0" {
		t.Fatalf("got %q", saw)
	}
	// Untrusted peer: ignore header
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "198.51.100.1:9"
	req2.Header.Set("X-Forwarded-For", "203.0.113.9")
	saw = ""
	h.ServeHTTP(httptest.NewRecorder(), req2)
	if saw != "198.51.100.1:9" {
		t.Fatalf("untrusted mutated: %q", saw)
	}
}
