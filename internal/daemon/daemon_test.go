package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// syncBuffer is a bytes.Buffer that the daemon's logger and the test can share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type addrs struct{ http, sock string }

// startDaemon runs the daemon in the background and waits until it listens.
// The returned stop function cancels it and returns its exit code.
func startDaemon(t *testing.T, args ...string) (addrs, *syncBuffer, func() int) {
	t.Helper()
	ready := make(chan addrs, 1)
	listening = func(h, s string) { ready <- addrs{h, s} }
	t.Cleanup(func() { listening = nil })
	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- run(ctx, args, logs) }()
	var a addrs
	select {
	case a = <-ready:
	case code := <-done:
		cancel()
		t.Fatalf("daemon exited early with %d: %s", code, logs)
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatalf("daemon did not start: %s", logs)
	}
	stopped := false
	var code int
	stop := func() int {
		if stopped {
			return code
		}
		stopped = true
		cancel()
		select {
		case code = <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("daemon did not stop: %s", logs)
		}
		return code
	}
	t.Cleanup(func() { stop() })
	return a, logs, stop
}

func unixClient(sock string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
}

func getOK(t *testing.T, c *http.Client, url string) map[string]any {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", url, resp.StatusCode, b)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("GET %s: %v: %s", url, err, b)
	}
	return m
}

func TestRunStartServeStop(t *testing.T) {
	dir := t.TempDir()
	a, logs, stop := startDaemon(t, "--data-dir", dir, "--http", "127.0.0.1:0", "--workers", "2")

	if want := filepath.Join(dir, "netwatch.sock"); a.sock != want {
		t.Fatalf("sock = %s, want %s", a.sock, want)
	}
	fi, err := os.Lstat(a.sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode = %v, want a socket with 0660", fi.Mode())
	}
	if h := getOK(t, &http.Client{Timeout: 5 * time.Second}, "http://"+a.http+"/api/v1/health"); h["ok"] != true {
		t.Fatalf("health over TCP: %v", h)
	}
	if h := getOK(t, unixClient(a.sock), "http://netwatch.sock/api/v1/health"); h["ok"] != true {
		t.Fatalf("health over the socket: %v", h)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit code %d, want 0: %s", code, logs)
	}
	if _, err := os.Lstat(a.sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind after stop: %v", err)
	}
	for _, p := range []string{"netwatch.db", "spool"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("%s not created: %v", p, err)
		}
	}
	for _, want := range []string{"daemon listening", "shutting down"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log has no %q: %s", want, logs)
		}
	}
	if _, err := net.DialTimeout("tcp", a.http, time.Second); err == nil {
		t.Fatal("TCP listener still open after stop")
	}
}

func TestRunRestartKeepsData(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(t.TempDir(), "custom.sock")
	spool := filepath.Join(t.TempDir(), "spool")
	args := []string{"--data-dir", dir, "--http", "127.0.0.1:0", "--sock", sock, "--spool-dir", spool, "--require-auth", "--trusted-proxies", "192.0.2.0/24"}
	a, _, stop := startDaemon(t, args...)
	if a.sock != sock {
		t.Fatalf("sock = %s, want %s", a.sock, sock)
	}
	// With --require-auth, loopback HTTP needs a token, but the same-user socket does not.
	resp, err := http.Get("http://" + a.http + "/api/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status over TCP with --require-auth: %d, want 401", resp.StatusCode)
	}
	uc := unixClient(sock)
	resp, err = uc.Post("http://netwatch.sock/api/v1/monitors", "application/json",
		strings.NewReader(`{"name":"keep","type":"tcp","target":"192.0.2.1:9"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("add over the socket: %d %s", resp.StatusCode, b)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(spool)); err != nil {
		t.Fatalf("spool dir not used: %v", err)
	}

	a, _, stop = startDaemon(t, args...)
	resp, err = unixClient(a.sock).Get("http://netwatch.sock/api/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"keep"`) {
		t.Fatalf("monitor lost across restart: %s", b)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

func TestRunSelfSignedTLS(t *testing.T) {
	dir := t.TempDir()
	a, _, stop := startDaemon(t, "--data-dir", dir, "--http", "127.0.0.1:0", "--tls-self-signed")
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test against a self-signed cert
	}}
	if h := getOK(t, c, "https://"+a.http+"/api/v1/health"); h["ok"] != true {
		t.Fatalf("health over TLS: %v", h)
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "tls")); err != nil {
		t.Fatalf("self-signed cert not kept under data-dir/tls: %v", err)
	}
}

func TestRunFlagErrorsStopBeforeAnyWork(t *testing.T) {
	cases := map[string][]string{
		"unknown flag":       {"--no-such-flag"},
		"extra argument":     {"stray"},
		"zero workers":       {"--workers", "0"},
		"zero spool":         {"--spool-capacity", "0"},
		"cert without key":   {"--tls-cert", "c.pem"},
		"key without cert":   {"--tls-key", "k.pem"},
		"bad trusted proxy":  {"--trusted-proxies", "not-a-cidr"},
		"bad workers number": {"--workers", "many"},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			args := append([]string{"--data-dir", dir, "--http", "127.0.0.1:0"}, extra...)
			var out syncBuffer
			if code := run(context.Background(), args, &out); code != 2 {
				t.Fatalf("exit %d, want 2: %s", code, out.String())
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("data dir created despite a flag error: %v", err)
			}
		})
	}
}

func TestRunFailures(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	t.Run("port in use", func(t *testing.T) {
		dir := t.TempDir()
		var out syncBuffer
		if code := run(context.Background(), []string{"--data-dir", dir, "--http", busy.Addr().String()}, &out); code != 1 {
			t.Fatalf("exit %d, want 1: %s", code, out.String())
		}
		if _, err := os.Lstat(filepath.Join(dir, "netwatch.sock")); !os.IsNotExist(err) {
			t.Fatalf("socket created though the TCP listen failed: %v", err)
		}
	})
	t.Run("missing cert files", func(t *testing.T) {
		dir := t.TempDir()
		var out syncBuffer
		args := []string{"--data-dir", dir, "--http", "127.0.0.1:0", "--tls-cert", filepath.Join(dir, "no.pem"), "--tls-key", filepath.Join(dir, "no.key")}
		if code := run(context.Background(), args, &out); code != 1 {
			t.Fatalf("exit %d, want 1: %s", code, out.String())
		}
	})
	t.Run("data dir is a file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var out syncBuffer
		if code := run(context.Background(), []string{"--data-dir", filepath.Join(f, "sub"), "--http", "127.0.0.1:0"}, &out); code != 1 {
			t.Fatalf("exit %d, want 1: %s", code, out.String())
		}
	})
	t.Run("socket path is a regular file", func(t *testing.T) {
		dir := t.TempDir()
		f := filepath.Join(dir, "keep.txt")
		if err := os.WriteFile(f, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out syncBuffer
		if code := run(context.Background(), []string{"--data-dir", dir, "--http", "127.0.0.1:0", "--sock", f}, &out); code != 1 {
			t.Fatalf("exit %d, want 1: %s", code, out.String())
		}
		if b, err := os.ReadFile(f); err != nil || string(b) != "keep" {
			t.Fatalf("daemon removed or changed a regular file at --sock: %v %q", err, b)
		}
	})
	t.Run("socket in use by another daemon", func(t *testing.T) {
		dir := t.TempDir()
		sock := filepath.Join(dir, "live.sock")
		live, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer live.Close()
		var out syncBuffer
		if code := run(context.Background(), []string{"--data-dir", dir, "--http", "127.0.0.1:0", "--sock", sock}, &out); code != 1 {
			t.Fatalf("exit %d, want 1: %s", code, out.String())
		}
		c, err := net.DialTimeout("unix", sock, time.Second)
		if err != nil {
			t.Fatalf("the live socket was removed: %v", err)
		}
		c.Close()
	})
}

func TestClearStaleSocket(t *testing.T) {
	dir := t.TempDir()
	if err := clearStaleSocket(filepath.Join(dir, "none.sock")); err != nil {
		t.Fatalf("missing path: %v", err)
	}
	stale := filepath.Join(dir, "stale.sock")
	l, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if err := clearStaleSocket(stale); err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale socket not removed: %v", err)
	}
}

func TestDefaultDataDir(t *testing.T) {
	t.Setenv("NETWATCH_DATA", "/srv/example")
	if got := defaultDataDir(); got != "/srv/example" {
		t.Fatalf("with NETWATCH_DATA: %s", got)
	}
	t.Setenv("NETWATCH_DATA", "")
	t.Setenv("HOME", "/home/example")
	if got, want := defaultDataDir(), "/home/example/.local/share/netwatch"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

// TestDocumentedCommandLinesParse checks that every daemon command line in the
// unit, the image, Compose, the README and the install guide uses real flags.
func TestDocumentedCommandLinesParse(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	lines := map[string][]string{}

	for _, l := range strings.Split(read("deploy/netwatch.service"), "\n") {
		if rest, ok := strings.CutPrefix(l, "ExecStart="); ok {
			f := strings.Fields(rest)
			lines["netwatch.service"] = f[2:] // binary, "daemon"
		}
	}

	for _, l := range strings.Split(read("deploy/Dockerfile"), "\n") {
		if rest, ok := strings.CutPrefix(l, "CMD "); ok {
			var argv []string
			if err := json.Unmarshal([]byte(rest), &argv); err != nil {
				t.Fatalf("Dockerfile CMD: %v", err)
			}
			lines["Dockerfile"] = argv[1:]
		}
	}

	var compose struct {
		Services map[string]struct {
			Command []string `yaml:"command"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(read("deploy/docker-compose.yml")), &compose); err != nil {
		t.Fatal(err)
	}
	lines["docker-compose.yml"] = compose.Services["netwatch"].Command[1:]

	re := regexp.MustCompile("netwatch daemon ([^\n`]*)")
	for _, doc := range []string{"README.md", "docs/INSTALL.md", "docs/TLS.md", "docs/BACKUP.md", "docs/SPOOL.md"} {
		for i, m := range re.FindAllStringSubmatch(read(doc), -1) {
			args := strings.Fields(strings.Split(m[1], "#")[0])
			lines[doc+"#"+string(rune('a'+i))] = args
		}
	}
	t.Logf("checked: %v", lines)
	if len(lines) < 4 {
		t.Fatalf("found too few command lines: %v", lines)
	}
	for where, args := range lines {
		fs, _ := newFlagSet(io.Discard)
		if err := fs.Parse(args); err != nil {
			t.Errorf("%s: %v: %v", where, args, err)
		}
	}
}

// TestRunEndsStreams checks that an open live stream ends when the daemon stops.
func TestRunEndsStreams(t *testing.T) {
	a, logs, stop := startDaemon(t, "--data-dir", t.TempDir(), "--http", "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	unix := unixClient(a.sock)
	unix.Timeout = 0
	streams := map[string]io.Reader{}
	for url, c := range map[string]*http.Client{
		"http://" + a.http + "/api/v1/events": {},
		"http://netwatch.sock/api/v1/events":  unix,
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", url, resp.StatusCode)
		}
		streams[url] = resp.Body
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, logs)
	}
	for url, body := range streams {
		if _, err := io.Copy(io.Discard, body); err != nil {
			t.Errorf("%s was still open after the stop: %v", url, err)
		}
	}
}

// TestRunDropsUnfinishedHeaders checks that a client that never ends its request
// headers loses its connection, on TCP and on the socket.
func TestRunDropsUnfinishedHeaders(t *testing.T) {
	old := readHeaderTimeout
	readHeaderTimeout = 50 * time.Millisecond
	a, _, stop := startDaemon(t, "--data-dir", t.TempDir(), "--http", "127.0.0.1:0")
	t.Cleanup(func() {
		stop()
		readHeaderTimeout = old
	})
	for network, addr := range map[string]string{"tcp": a.http, "unix": a.sock} {
		c, err := net.Dial(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: localhost\r\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Errorf("%s: the connection stayed open: %v", network, err)
		}
	}
}
