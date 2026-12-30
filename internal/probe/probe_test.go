package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"netwatch/internal/buildinfo"
	"netwatch/internal/domain"
)

func ctxTimeout(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// expiredCtx has a deadline in the past.
func expiredCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return ctx
}

// closedAddr is a loopback address with nothing listening.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// silentServer accepts connections and never writes; it closes them at test end.
func silentServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return ln.Addr().String()
}

func wantNoRTT(t *testing.T, obs domain.Observation) {
	t.Helper()
	if obs.OK != 0 || len(obs.RTTsNs) != 0 {
		t.Fatalf("failed check must have ok=0 and no RTT: ok=%d rtts=%v", obs.OK, obs.RTTsNs)
	}
}

// --- registry ---

func TestRegistry(t *testing.T) {
	r := NewRegistry(NewTCPProbe(), NewHTTPProbe(), NewTLSProbe(), NewSSHProbe(), NewDNSProbe(), NewICMPProbe())
	for _, ct := range []domain.CheckType{domain.CheckTCP, domain.CheckHTTP, domain.CheckTLS, domain.CheckSSH, domain.CheckDNS, domain.CheckICMP} {
		p, err := r.Get(ct)
		if err != nil || p.Type() != ct {
			t.Fatalf("Get(%s) = %v, %v", ct, p, err)
		}
	}
	if _, err := r.Get("nope"); err == nil {
		t.Fatal("want error for unknown type")
	}
	if _, err := r.Check(context.Background(), domain.MonitorSpec{Type: "nope"}); err == nil {
		t.Fatal("Check: want error for unknown type")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	obs, err := r.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Type: domain.CheckTCP, Target: ln.Addr().String()})
	if err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("%+v %v", obs, err)
	}
}

// --- HTTP ---

func TestHTTPStatusAndRequestShape(t *testing.T) {
	var got struct {
		method, body, ctype, header, auth string
	}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got.method, got.body = r.Method, string(b)
		got.ctype, got.header, got.auth = r.Header.Get("Content-Type"), r.Header.Get("X-Api-Key"), r.Header.Get("Authorization")
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	p := NewHTTPProbe()
	obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{
		MonitorID: "m1", Target: strings.TrimPrefix(srv.URL, "http://"), // no scheme: http is assumed
		Params: map[string]string{
			"method": "POST", "body": "ping", "content_type": "text/plain",
			"header": "X-Api-Key: k1", "authorization": "Bearer t1", "expect_status": "201",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeOK || obs.HTTPStatus != 201 || obs.OK != 1 || len(obs.RTTsNs) != 1 || obs.Sent != 1 {
		t.Fatalf("obs = %+v", obs)
	}
	if obs.ResolvedIP != "127.0.0.1" || obs.MonitorID != "m1" {
		t.Fatalf("resolved_ip=%q monitor=%q", obs.ResolvedIP, obs.MonitorID)
	}
	mu.Lock()
	defer mu.Unlock()
	if got.method != "POST" || got.body != "ping" || got.ctype != "text/plain" || got.header != "k1" || got.auth != "Bearer t1" {
		t.Fatalf("server saw %+v", got)
	}
}

// TestHTTPUserAgent: a check names itself netwatch, since some sites refuse Go's
// default name. The header parameter can set another name, for its own host only.
func TestHTTPUserAgent(t *testing.T) {
	seen := make(chan string, 1)
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- r.UserAgent()
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/away" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		seen <- r.UserAgent()
	}))
	defer first.Close()
	own := "netwatch/" + buildinfo.Version
	for _, tc := range []struct{ name, path, header, want string }{
		{"default", "/", "", own},
		{"set by the monitor", "/", "User-Agent: probe-1", "probe-1"},
		{"set, then sent to another host", "/away", "User-Agent: probe-1", own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := domain.MonitorSpec{Target: first.URL + tc.path, Params: map[string]string{"header": tc.header}}
			obs, err := NewHTTPProbe().Check(ctxTimeout(t, 2*time.Second), spec)
			if err != nil || obs.Outcome != domain.OutcomeOK {
				t.Fatalf("obs = %+v, err = %v", obs, err)
			}
			if got := <-seen; got != tc.want {
				t.Fatalf("User-Agent = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHTTPFailuresHaveNoRTT(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/500" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"status":"up","n":3,"f":1.5,"ok":true,"z":null,"o":{"a":1},"l":[1]}`))
	}))
	defer srv.Close()
	p := NewHTTPProbe()
	cases := []struct {
		name, path string
		params     map[string]string
		msg        string
	}{
		{"status", "/500", nil, "status 500 want 200"},
		{"keyword", "/", map[string]string{"expect_keyword": "down"}, "keyword not found"},
		{"json path", "/", map[string]string{"expect_json_path": "missing.x"}, "json path not found"},
		{"json through scalar", "/", map[string]string{"expect_json_path": "status.x"}, "json path not found"},
		{"json value", "/", map[string]string{"expect_json_path": "status", "expect_json_value": "down"}, "want \"down\""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: srv.URL + c.path, Params: c.params})
			if err != nil {
				t.Fatal(err)
			}
			if obs.Outcome != domain.OutcomeFail || !strings.Contains(obs.Message, c.msg) {
				t.Fatalf("outcome=%s msg=%q", obs.Outcome, obs.Message)
			}
			wantNoRTT(t, obs)
		})
	}
	for path, want := range map[string]string{"n": "3", "f": "1.5", "ok": "true", "z": "null", "o": `{"a":1}`, "l": "[1]"} {
		obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: srv.URL,
			Params: map[string]string{"expect_json_path": path, "expect_json_value": want}})
		if err != nil || obs.Outcome != domain.OutcomeOK {
			t.Fatalf("json %s=%s: %+v %v", path, want, obs, err)
		}
	}
}

func TestHTTPBadExpectStatusIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	for _, bad := range []string{"ok", "2000", "-1"} {
		obs, err := NewHTTPProbe().Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: srv.URL,
			Params: map[string]string{"expect_status": bad}})
		if err != nil {
			t.Fatal(err)
		}
		if obs.Outcome != domain.OutcomeError || !strings.Contains(obs.Message, "expect_status") {
			t.Fatalf("expect_status=%q: outcome=%s msg=%q", bad, obs.Outcome, obs.Message)
		}
	}
}

// roundTrip answers a request without a network.
type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// TestRedirectToPlainHTTPDropsTheCredentials stays on one name. In a URL with no
// port, only the scheme shows that the next request goes in clear text.
func TestRedirectToPlainHTTPDropsTheCredentials(t *testing.T) {
	for _, c := range []struct {
		from, to string
		keeps    bool
	}{
		{"https://example.com/", "http://example.com/login", false},
		{"https://example.com/", "https://example.com/login", true},
		{"http://example.com/", "https://example.com/login", true},
		{"http://example.com/", "http://example.com/login", true},
	} {
		var got http.Header
		p := NewHTTPProbe()
		p.Client.Transport = roundTrip(func(r *http.Request) *http.Response {
			resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}
			if r.URL.String() == c.from {
				resp.StatusCode = http.StatusTemporaryRedirect
				resp.Header.Set("Location", c.to)
			} else {
				got = r.Header
			}
			return resp
		})
		obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: c.from,
			Params: map[string]string{"authorization": "Bearer secret", "header": "X-Api-Key: secret"}})
		if err != nil || obs.Outcome != domain.OutcomeOK {
			t.Fatalf("%s to %s: %+v %v", c.from, c.to, obs, err)
		}
		if kept := got.Get("Authorization") != "" && got.Get("X-Api-Key") != ""; kept != c.keeps || (!kept && len(got["Authorization"])+len(got["X-Api-Key"]) > 0) {
			t.Errorf("%s to %s: headers %v, want the credentials kept: %v", c.from, c.to, got, c.keeps)
		}
	}
}

func TestHTTPRedirects(t *testing.T) {
	type seen struct{ auth, key, cookie string }
	var mu sync.Mutex
	var other seen
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		other = seen{r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Header.Get("Cookie")}
		mu.Unlock()
		_, _ = w.Write([]byte("landed"))
	}))
	defer otherSrv.Close()
	var same seen
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			mu.Lock()
			same = seen{r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Header.Get("Cookie")}
			mu.Unlock()
			_, _ = w.Write([]byte("landed"))
		case "/cross":
			http.Redirect(w, r, otherSrv.URL+"/", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	}))
	defer srv.Close()
	params := map[string]string{"authorization": "Bearer secret", "header": "X-Api-Key: secret", "expect_keyword": "landed"}
	p := NewHTTPProbe()

	obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: srv.URL + "/same", Params: params})
	if err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("same host: %+v %v", obs, err)
	}
	mu.Lock()
	if same.auth != "Bearer secret" || same.key != "secret" {
		t.Fatalf("same-host redirect lost headers: %+v", same)
	}
	mu.Unlock()

	// Another port is another origin: no credentials go there.
	obs, err = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: srv.URL + "/cross", Params: params})
	if err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("cross host: %+v %v", obs, err)
	}
	mu.Lock()
	if other.auth != "" || other.key != "" {
		t.Fatalf("credentials forwarded across hosts: %+v", other)
	}
	mu.Unlock()

	obs, err = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: srv.URL + "/loop"})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeFail || !strings.Contains(obs.Message, "too many redirects") {
		t.Fatalf("loop: outcome=%s msg=%q", obs.Outcome, obs.Message)
	}
}

// TestHTTPHasNoTimeoutOfItsOwn keeps a limit in the client from cutting off a
// monitor whose timeout is longer. The scheduler puts the timeout in the context.
func TestHTTPHasNoTimeoutOfItsOwn(t *testing.T) {
	if d := NewHTTPProbe().Client.Timeout; d != 0 {
		t.Fatalf("the client stops each request at %s", d)
	}
}

func TestHTTPTimeoutAndErrors(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	p := NewHTTPProbe()
	obs, err := p.Check(ctxTimeout(t, 50*time.Millisecond), domain.MonitorSpec{Target: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeTimeout || obs.Timeouts != 1 {
		t.Fatalf("timeout: %+v", obs)
	}
	wantNoRTT(t, obs)

	obs, _ = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: "http://" + closedAddr(t)})
	if obs.Outcome != domain.OutcomeFail || obs.Message == "" {
		t.Fatalf("refused: %+v", obs)
	}
	// The clients show the target beside the message, so the cause comes first.
	addr := closedAddr(t)
	refused, _ := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: "http://user:pass@" + addr + "/long/path"})
	if !strings.HasPrefix(refused.Message, "dial tcp "+addr) || !strings.HasSuffix(refused.Message, "connection refused") {
		t.Errorf("refused: %q", refused.Message)
	}
	hop := httptest.NewServer(http.RedirectHandler("https://"+addr+"/?key=secret", http.StatusFound))
	defer hop.Close()
	refused, _ = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: hop.URL})
	if !strings.HasPrefix(refused.Message, "dial tcp ") || !strings.HasSuffix(refused.Message, "(after a redirect to https://"+addr+")") {
		t.Errorf("refused after a redirect: %q", refused.Message)
	}
	obs, _ = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: "http://[::1"})
	if obs.Outcome != domain.OutcomeError {
		t.Fatalf("bad URL: %+v", obs)
	}
}

func TestJSONPathString(t *testing.T) {
	if _, ok := jsonPathString([]byte("not json"), "a"); ok {
		t.Fatal("bad JSON must not match")
	}
	if v, ok := jsonPathString([]byte(`{"a":{"b":"c"}}`), "a.b"); !ok || v != "c" {
		t.Fatalf("got %q %v", v, ok)
	}
}

// --- TCP ---

func TestTCPProbe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	p := NewTCPProbe()
	obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{MonitorID: "m", Target: ln.Addr().String()})
	if err != nil || obs.Outcome != domain.OutcomeOK || obs.OK != 1 || len(obs.RTTsNs) != 1 || obs.ResolvedIP != "127.0.0.1" {
		t.Fatalf("ok: %+v %v", obs, err)
	}
	obs, _ = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: closedAddr(t)})
	if obs.Outcome != domain.OutcomeFail || obs.Message == "" {
		t.Fatalf("refused: %+v", obs)
	}
	wantNoRTT(t, obs)
	obs, _ = p.Check(expiredCtx(t), domain.MonitorSpec{Target: ln.Addr().String()})
	if obs.Outcome != domain.OutcomeTimeout || obs.Timeouts != 1 {
		t.Fatalf("deadline: %+v", obs)
	}
}

// --- TLS ---

func selfSignedCert(t *testing.T, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com", "localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    notAfter.Add(-90 * 24 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func tlsServer(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				_ = c.(*tls.Conn).Handshake()
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestTLSExpiry(t *testing.T) {
	now := time.Now()
	long := tlsServer(t, selfSignedCert(t, now.Add(30*24*time.Hour)))
	soon := tlsServer(t, selfSignedCert(t, now.Add(5*24*time.Hour)))
	gone := tlsServer(t, selfSignedCert(t, now.Add(-24*time.Hour)))
	p := NewTLSProbe()
	cases := []struct {
		name, addr string
		params     map[string]string
		want       domain.Outcome
		ok         int
	}{
		{"30 days left", long, map[string]string{"insecure": "1"}, domain.OutcomeOK, 1},
		{"5 days left, warn 14", soon, map[string]string{"insecure": "1"}, domain.OutcomeDegraded, 1},
		{"5 days left, warn 3", soon, map[string]string{"insecure": "1", "warn_days": "3"}, domain.OutcomeOK, 1},
		{"bad warn_days keeps 14", soon, map[string]string{"insecure": "1", "warn_days": "x"}, domain.OutcomeDegraded, 1},
		{"expired", gone, map[string]string{"insecure": "1"}, domain.OutcomeFail, 0},
		{"self-signed, verified", long, nil, domain.OutcomeFail, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs, err := p.Check(ctxTimeout(t, 3*time.Second), domain.MonitorSpec{Target: c.addr, Params: c.params})
			if err != nil {
				t.Fatal(err)
			}
			if obs.Outcome != c.want || obs.OK != c.ok {
				t.Fatalf("outcome=%s ok=%d msg=%q", obs.Outcome, obs.OK, obs.Message)
			}
			if c.ok == 0 {
				wantNoRTT(t, obs)
			} else if len(obs.RTTsNs) != 1 || !strings.Contains(obs.Message, "not_after=") {
				t.Fatalf("rtts=%v msg=%q", obs.RTTsNs, obs.Message)
			}
		})
	}
}

func TestTLSResolvedIPIsAnAddress(t *testing.T) {
	addr := tlsServer(t, selfSignedCert(t, time.Now().Add(30*24*time.Hour)))
	_, port, _ := net.SplitHostPort(addr)
	obs, err := NewTLSProbe().Check(ctxTimeout(t, 3*time.Second), domain.MonitorSpec{
		Target: "localhost:" + port, Params: map[string]string{"insecure": "1"}})
	if err != nil || obs.Outcome != domain.OutcomeOK {
		t.Fatalf("%+v %v", obs, err)
	}
	if net.ParseIP(obs.ResolvedIP) == nil {
		t.Fatalf("resolved_ip = %q, want an IP address", obs.ResolvedIP)
	}
}

func TestTLSTimeoutsAndRefused(t *testing.T) {
	p := NewTLSProbe()
	obs, _ := p.Check(ctxTimeout(t, 100*time.Millisecond), domain.MonitorSpec{Target: silentServer(t)})
	if obs.Outcome != domain.OutcomeTimeout || obs.Timeouts != 1 {
		t.Fatalf("silent server: outcome=%s timeouts=%d msg=%q", obs.Outcome, obs.Timeouts, obs.Message)
	}
	obs, _ = p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: closedAddr(t)})
	if obs.Outcome != domain.OutcomeFail {
		t.Fatalf("refused: %+v", obs)
	}
	obs, _ = p.Check(expiredCtx(t), domain.MonitorSpec{Target: closedAddr(t)})
	if obs.Outcome != domain.OutcomeTimeout {
		t.Fatalf("deadline: %+v", obs)
	}
}

// --- SSH ---

func bannerServer(t *testing.T, banner string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(banner))
			_ = c.Close()
		}
	}()
	return ln.Addr().String()
}

func TestSSHProbe(t *testing.T) {
	p := NewSSHProbe()
	ok := bannerServer(t, "SSH-2.0-OpenSSH_9.9 test\r\n")
	obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: ok,
		Params: map[string]string{"expect_banner": "OpenSSH"}})
	if err != nil || obs.Outcome != domain.OutcomeOK || obs.OK != 1 || len(obs.RTTsNs) != 1 || obs.Message != "SSH-2.0-OpenSSH_9.9 test" {
		t.Fatalf("ok: %+v %v", obs, err)
	}
	cases := []struct {
		name, addr string
		params     map[string]string
		want       domain.Outcome
		msg        string
	}{
		{"banner mismatch", ok, map[string]string{"expect_banner": "dropbear"}, domain.OutcomeFail, "missing"},
		{"not ssh", bannerServer(t, "220 smtp.example.com ESMTP\r\n"), nil, domain.OutcomeFail, "unexpected banner"},
		{"closed early", bannerServer(t, ""), nil, domain.OutcomeFail, "banner read"},
		{"no line end", bannerServer(t, strings.Repeat("A", 4<<20)), nil, domain.OutcomeFail, "no line end in the first 1024 bytes"},
		{"refused", closedAddr(t), nil, domain.OutcomeFail, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: c.addr, Params: c.params})
			if err != nil {
				t.Fatal(err)
			}
			if obs.Outcome != c.want || !strings.Contains(obs.Message, c.msg) {
				t.Fatalf("outcome=%s msg=%q", obs.Outcome, obs.Message)
			}
			wantNoRTT(t, obs)
		})
	}
	obs, _ = p.Check(ctxTimeout(t, 100*time.Millisecond), domain.MonitorSpec{Target: silentServer(t)})
	if obs.Outcome != domain.OutcomeTimeout || obs.Timeouts != 1 {
		t.Fatalf("silent server: outcome=%s timeouts=%d msg=%q", obs.Outcome, obs.Timeouts, obs.Message)
	}
	obs, _ = p.Check(expiredCtx(t), domain.MonitorSpec{Target: ok})
	if obs.Outcome != domain.OutcomeTimeout {
		t.Fatalf("deadline: %+v", obs)
	}
}

// --- DNS ---

// dnsServer answers on UDP and TCP at one loopback port:
// ok.example.com A 192.0.2.1 and AAAA 2001:db8::1; alias.example.com CNAME ok;
// txt.example.com TXT; big.example.com TXT, truncated over UDP. Others: NXDOMAIN.
func dnsServer(t *testing.T) string {
	t.Helper()
	var pc net.PacketConn
	var ln net.Listener
	for i := 0; ; i++ {
		var err error
		pc, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ln, err = net.Listen("tcp", pc.LocalAddr().String())
		if err == nil {
			break
		}
		_ = pc.Close()
		if i == 10 {
			t.Fatalf("no free port pair: %v", err)
		}
	}
	t.Cleanup(func() { _ = pc.Close(); _ = ln.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if resp := dnsAnswer(buf[:n], true); resp != nil {
				_, _ = pc.WriteTo(resp, addr)
			}
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				var l [2]byte
				for {
					if _, err := io.ReadFull(c, l[:]); err != nil {
						return
					}
					msg := make([]byte, binary.BigEndian.Uint16(l[:]))
					if _, err := io.ReadFull(c, msg); err != nil {
						return
					}
					resp := dnsAnswer(msg, false)
					if resp == nil {
						return
					}
					_, _ = c.Write(append([]byte{byte(len(resp) >> 8), byte(len(resp))}, resp...))
				}
			}()
		}
	}()
	return pc.LocalAddr().String()
}

func dnsAnswer(req []byte, udp bool) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(req)
	if err != nil {
		return nil
	}
	q, err := p.Question()
	if err != nil {
		return nil
	}
	name := strings.ToLower(q.Name.String())
	hdr := dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true, RecursionDesired: h.RecursionDesired, RecursionAvailable: true}
	switch name {
	case "ok.example.com.", "alias.example.com.", "txt.example.com.", "big.example.com.":
	default:
		hdr.RCode = dnsmessage.RCodeNameError
	}
	if udp && name == "big.example.com." {
		hdr.Truncated = true
	}
	b := dnsmessage.NewBuilder(nil, hdr)
	_ = b.StartQuestions()
	_ = b.Question(q)
	_ = b.StartAnswers()
	rh := dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60}
	okName := dnsmessage.MustNewName("ok.example.com.")
	if hdr.RCode == dnsmessage.RCodeSuccess && !hdr.Truncated {
		switch {
		case name == "alias.example.com.":
			_ = b.CNAMEResource(rh, dnsmessage.CNAMEResource{CNAME: okName})
			if q.Type == dnsmessage.TypeA {
				_ = b.AResource(dnsmessage.ResourceHeader{Name: okName, Class: dnsmessage.ClassINET, TTL: 60},
					dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}})
			}
		case name == "ok.example.com." && q.Type == dnsmessage.TypeA:
			_ = b.AResource(rh, dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}})
		case name == "ok.example.com." && q.Type == dnsmessage.TypeAAAA:
			var a [16]byte
			copy(a[:], net.ParseIP("2001:db8::1"))
			_ = b.AAAAResource(rh, dnsmessage.AAAAResource{AAAA: a})
		case (name == "txt.example.com." || name == "big.example.com.") && q.Type == dnsmessage.TypeTXT:
			_ = b.TXTResource(rh, dnsmessage.TXTResource{TXT: []string{"v=test " + strings.Repeat("x", 40)}})
		}
	}
	out, err := b.Finish()
	if err != nil {
		return nil
	}
	return out
}

func TestDNSProbe(t *testing.T) {
	server := dnsServer(t)
	p := NewDNSProbe()
	cases := []struct {
		name, target, qtype, expect string
		want                        domain.Outcome
		resolved                    string
	}{
		{"A", "ok.example.com.", "A", "192.0.2.1", domain.OutcomeOK, "192.0.2.1"},
		{"A default qtype", "ok.example.com.", "", "", domain.OutcomeOK, "192.0.2.1"},
		{"A wrong answer", "ok.example.com.", "A", "192.0.2.99", domain.OutcomeFail, ""},
		{"AAAA", "ok.example.com.", "aaaa", "2001:db8::1", domain.OutcomeOK, "2001:db8::1"},
		{"ANY", "ok.example.com.", "ANY", "2001:db8::1", domain.OutcomeOK, ""},
		{"CNAME", "alias.example.com.", "CNAME", "OK.example.com.", domain.OutcomeOK, "ok.example.com."},
		{"TXT", "txt.example.com.", "TXT", "", domain.OutcomeOK, ""},
		{"TXT over TCP after truncation", "big.example.com.", "TXT", "", domain.OutcomeOK, ""},
		{"NXDOMAIN", "missing.example.com.", "A", "", domain.OutcomeFail, ""},
		{"unsupported qtype", "ok.example.com.", "MX", "", domain.OutcomeError, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs, err := p.Check(ctxTimeout(t, 3*time.Second), domain.MonitorSpec{Target: c.target,
				Params: map[string]string{"server": server, "qtype": c.qtype, "expect": c.expect}})
			if err != nil {
				t.Fatal(err)
			}
			if obs.Outcome != c.want {
				t.Fatalf("outcome=%s msg=%q", obs.Outcome, obs.Message)
			}
			if c.want != domain.OutcomeOK {
				wantNoRTT(t, obs)
				return
			}
			if obs.OK != 1 || len(obs.RTTsNs) != 1 {
				t.Fatalf("ok=%d rtts=%v", obs.OK, obs.RTTsNs)
			}
			if c.resolved != "" && obs.ResolvedIP != c.resolved {
				t.Fatalf("resolved=%q want %q", obs.ResolvedIP, c.resolved)
			}
		})
	}
	obs, _ := p.Check(expiredCtx(t), domain.MonitorSpec{Target: "ok.example.com.", Params: map[string]string{"server": server}})
	if obs.Outcome != domain.OutcomeTimeout {
		t.Fatalf("deadline: %+v", obs)
	}
}

// --- ICMP ---

func TestPeerIPMatches(t *testing.T) {
	want := net.ParseIP("192.0.2.1")
	cases := []struct {
		peer net.Addr
		ok   bool
	}{
		{&net.IPAddr{IP: net.ParseIP("192.0.2.1")}, true},
		{&net.UDPAddr{IP: net.ParseIP("::ffff:192.0.2.1")}, true},
		{&net.UDPAddr{IP: net.ParseIP("192.0.2.2")}, false},
		{&net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 7}, true},
	}
	for _, c := range cases {
		if got := peerIPMatches(c.peer, want); got != c.ok {
			t.Errorf("peerIPMatches(%v) = %v", c.peer, got)
		}
	}
	if peerIPMatches(&net.IPAddr{IP: want}, nil) {
		t.Error("nil want must not match")
	}
}

func TestResolveIP(t *testing.T) {
	ctx := ctxTimeout(t, 2*time.Second)
	ip, err := resolveIP(ctx, "198.51.100.7", domain.IPAny)
	if err != nil || ip.String() != "198.51.100.7" {
		t.Fatalf("literal: %v %v", ip, err)
	}
	ip, err = resolveIP(ctx, "fe80::1%eth0", domain.IPAny)
	if err != nil || ip.Zone != "eth0" || ip.String() != "fe80::1%eth0" {
		t.Fatalf("link-local literal: %v %v", ip, err)
	}
	ip, err = resolveIP(ctx, "localhost", domain.IPv4)
	if err != nil || ip.IP.To4() == nil {
		t.Fatalf("localhost v4: %v %v", ip, err)
	}
	if _, err := resolveIP(ctx, "localhost", domain.IPAny); err != nil {
		t.Fatalf("localhost any: %v", err)
	}
}

func TestICMPResolveErrorAndDeadline(t *testing.T) {
	obs, _ := NewICMPProbe().Check(expiredCtx(t), domain.MonitorSpec{Target: "host.invalid"})
	if obs.Outcome != domain.OutcomeError {
		t.Fatalf("unresolvable: %+v", obs)
	}
	o, _ := finishICMPErr(domain.Observation{Sent: 1}, time.Now(), io.ErrUnexpectedEOF, context.Background())
	if o.Outcome != domain.OutcomeError || o.Message == "" {
		t.Fatalf("plain error: %+v", o)
	}
	o, _ = finishICMPErr(domain.Observation{Sent: 1}, time.Now(), io.ErrUnexpectedEOF, expiredCtx(t))
	if o.Outcome != domain.OutcomeTimeout || o.Timeouts != 1 {
		t.Fatalf("deadline error: %+v", o)
	}
}

// TestICMPLoopback pings this host over IPv4 and IPv6. It needs the unprivileged
// ping socket: the process group must be inside net.ipv4.ping_group_range, which
// is for both. Without it (and without CAP_NET_RAW) the probe reports a
// collector error, which the test checks instead.
func TestICMPLoopback(t *testing.T) {
	for _, tc := range []struct {
		pn       pingNet
		ip       string
		withPort string
	}{{ping4, "127.0.0.1", "127.0.0.1:80"}, {ping6, "::1", "[::1]:80"}} {
		t.Run(tc.ip, func(t *testing.T) {
			p := NewICMPProbe()
			obs, err := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{MonitorID: "m", Target: tc.ip})
			if err != nil {
				t.Fatal(err)
			}
			c, _, oerr := tc.pn.open()
			if oerr != nil {
				if obs.Outcome != domain.OutcomeError || !obs.CollectorSelf || !strings.Contains(obs.Message, "CAP_NET_RAW") {
					t.Fatalf("no ICMP socket: want collector error, got %+v", obs)
				}
				t.Skip("no ICMP socket here: ", oerr)
			}
			_ = c.Close()
			if obs.Outcome != domain.OutcomeOK || obs.OK != 1 || len(obs.RTTsNs) != 1 || obs.ResolvedIP != tc.ip {
				t.Fatalf("ping %s: %+v", tc.ip, obs)
			}
			// The latency is that of the echo, not of the lookup and the socket.
			if obs.RTTsNs[0] <= 0 || obs.RTTsNs[0] >= obs.ElapsedNs {
				t.Fatalf("latency %d ns of a check of %d ns", obs.RTTsNs[0], obs.ElapsedNs)
			}
			// Each echo uses a new sequence number.
			obs2, _ := p.Check(ctxTimeout(t, 2*time.Second), domain.MonitorSpec{Target: tc.withPort})
			if obs2.Outcome != domain.OutcomeOK {
				t.Fatalf("second ping (host:port target): %+v", obs2)
			}
		})
	}
}

// TestCancelEndsEachProbe checks a target that accepts and never answers. A stop
// of the daemon must not wait for the timeout.
func TestCancelEndsEachProbe(t *testing.T) {
	for name, p := range map[string]Probe{"http": NewHTTPProbe(), "tls": NewTLSProbe(), "ssh": NewSSHProbe()} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			ended := make(chan domain.Observation, 1)
			go func() {
				obs, _ := p.Check(ctx, domain.MonitorSpec{Target: ln.Addr().String()})
				ended <- obs
			}()
			c, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			cancel()
			select {
			case obs := <-ended:
				if obs.Outcome != domain.OutcomeTimeout {
					t.Errorf("%+v", obs)
				}
			case <-time.After(10 * time.Second):
				t.Error("the probe goes on after the cancel")
			}
		})
	}
}
