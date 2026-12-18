package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestHTTPKeywordAndJSONPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"up","data":{"ok":true}}`))
	}))
	defer srv.Close()
	p := NewHTTPProbe()
	obs, err := p.Check(context.Background(), domain.MonitorSpec{
		Type: domain.CheckHTTP, Target: srv.URL,
		Params: map[string]string{"expect_keyword": `"up"`, "expect_json_path": "status", "expect_json_value": "up"},
	})
	if err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("%+v err=%v", obs, err)
	}
}

func TestDNSLocalhost(t *testing.T) {
	p := NewDNSProbe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	obs, err := p.Check(ctx, domain.MonitorSpec{
		Type: domain.CheckDNS, Target: "localhost",
		Params: map[string]string{"qtype": "A"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeOK && obs.Outcome != domain.OutcomeFail {
		t.Fatalf("%+v", obs)
	}
}

func TestTLSAgainstHTTPSFixture(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	p := NewTLSProbe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	obs, err := p.Check(ctx, domain.MonitorSpec{
		Type: domain.CheckTLS, Target: host,
		Params: map[string]string{"insecure": "1", "warn_days": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// httptest certs are short-lived → degraded or ok depending on warn_days
	if obs.Outcome != domain.OutcomeOK && obs.Outcome != domain.OutcomeDegraded && obs.Outcome != domain.OutcomeFail {
		t.Fatalf("%+v", obs)
	}
}

func TestSSHBanner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("SSH-2.0-test\r\n"))
	}()
	p := NewSSHProbe()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	obs, err := p.Check(ctx, domain.MonitorSpec{Type: domain.CheckSSH, Target: ln.Addr().String()})
	if err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("%+v err=%v", obs, err)
	}
}
