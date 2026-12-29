package api_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"netwatch/internal/api"
)

// TestUnfinishedBodyIsDropped sends a request with no token and only the start
// of its body. The client must get its 401, and lose the connection.
func TestUnfinishedBodyIsDropped(t *testing.T) {
	api.SetBodyTimeout(t, 50*time.Millisecond)
	srv, _, _ := setupAPI(t)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	c, err := net.Dial("tcp", hs.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, "POST /api/v1/monitors HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1000\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("%v %v, want 401", resp, err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadByte(); err != io.EOF {
		t.Fatalf("the connection is still open: %v", err)
	}
}

// TestBodyLimitEndsWithTheBody has a handler that reads the body and then works
// for longer than the limit. That must not look like a client that left.
func TestBodyLimitEndsWithTheBody(t *testing.T) {
	const limit = 200 * time.Millisecond
	api.SetBodyTimeout(t, limit)
	hs := httptest.NewServer(api.LimitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, err := io.ReadAll(r.Body); err != nil || string(b) != "{}" {
			t.Errorf("body %q %v", b, err)
		}
		select {
		case <-r.Context().Done():
			w.WriteHeader(http.StatusTeapot)
		case <-time.After(2 * limit):
		}
	})))
	defer hs.Close()
	resp, err := http.Post(hs.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal("the limit of the body ended the request")
	}
}
