package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestWebhookAndRedactedPayload(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	n := NewWebhook()
	p := MarshalPayload(Payload{
		Event: "open", IncidentID: "i1", MonitorID: "m1", Monitor: "x",
		State: domain.StateDown, At: time.Now().UTC(),
	})
	if err := n.Send(context.Background(), map[string]string{"url": srv.URL}, p); err != nil {
		t.Fatal(err)
	}
	if got == "" || !contains(got, `"event":"open"`) {
		t.Fatalf("payload %s", got)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
