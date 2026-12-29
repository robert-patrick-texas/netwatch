package notify_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/notify"
)

func payload() []byte {
	return notify.MarshalPayload(notify.Payload{
		Event: "open", IncidentID: "i1", MonitorID: "m1", Monitor: "web",
		State: domain.StateDown, Message: "timeout", At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	})
}

// when is the time of payload, as the text channels give it.
const when = "2026-12-01 00:00:00 UTC"

type captured struct {
	mu     sync.Mutex
	path   string
	header http.Header
	body   string
	n      int
}

func recorder(t *testing.T, status int) (*httptest.Server, *captured) {
	t.Helper()
	c := &captured{}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.path, c.header, c.body = r.URL.EscapedPath(), r.Header.Clone(), string(b)
		c.n++
		c.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(hs.Close)
	return hs, c
}

func TestRegistry(t *testing.T) {
	reg := notify.NewRegistry(notify.NewWebhook(), notify.NewNtfy(), notify.NewSMTP(),
		notify.NewSlack(), notify.NewDiscord(), notify.NewTelegram())
	for _, typ := range []string{"webhook", "ntfy", "smtp", "slack", "discord", "telegram"} {
		n, err := reg.Get(typ)
		if err != nil || n.Type() != typ {
			t.Fatalf("%s: %v", typ, err)
		}
	}
	if _, err := reg.Get("pager"); err == nil {
		t.Fatal("unknown type accepted")
	}
}

func TestWebhookSendsJSONAndToken(t *testing.T) {
	hs, c := recorder(t, 204)
	err := notify.NewWebhook().Send(context.Background(), map[string]string{"webhook_url": hs.URL + "/hook", "token": "tk"}, payload())
	if err != nil {
		t.Fatal(err)
	}
	var p notify.Payload
	if err := json.Unmarshal([]byte(c.body), &p); err != nil || p.Monitor != "web" || p.Event != "open" {
		t.Fatalf("body %q: %v", c.body, err)
	}
	if c.path != "/hook" || c.header.Get("Authorization") != "Bearer tk" || c.header.Get("Content-Type") != "application/json" {
		t.Fatalf("path=%s header=%v", c.path, c.header)
	}
}

func TestWebhookErrors(t *testing.T) {
	ctx := context.Background()
	w := notify.NewWebhook()
	if err := w.Send(ctx, map[string]string{}, payload()); err == nil {
		t.Fatal("no url accepted")
	}
	hs, _ := recorder(t, 500)
	if err := w.Send(ctx, map[string]string{"url": hs.URL}, payload()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("500 not reported: %v", err)
	}
	if err := w.Send(ctx, map[string]string{"url": "http://127.0.0.1:0/\x7f"}, payload()); err == nil {
		t.Fatal("bad url accepted")
	}
}

func TestHTTPHeaderInjectionRefused(t *testing.T) {
	hs, c := recorder(t, 200)
	ctx := context.Background()
	evil := "tk\r\nX-Injected: 1"
	if err := notify.NewWebhook().Send(ctx, map[string]string{"url": hs.URL, "token": evil}, payload()); err == nil {
		t.Fatal("webhook: CR/LF in token accepted")
	}
	if err := notify.NewNtfy().Send(ctx, map[string]string{"server": hs.URL, "topic": "a", "token": evil}, payload()); err == nil {
		t.Fatal("ntfy: CR/LF in token accepted")
	}
	if c.n != 0 {
		t.Fatalf("a request with an injected header reached the server")
	}
}

func TestNtfy(t *testing.T) {
	hs, c := recorder(t, 200)
	ctx := context.Background()
	n := notify.NewNtfy()
	if err := n.Send(ctx, map[string]string{"server": hs.URL + "/", "topic": "ops/alerts?x=1", "token": "tk"}, payload()); err != nil {
		t.Fatal(err)
	}
	if c.path != "/ops%2Falerts%3Fx=1" {
		t.Fatalf("topic must stay one path segment: %s", c.path)
	}
	if c.body != "open web: down\n"+when || c.header.Get("Title") != "netwatch" || c.header.Get("Authorization") != "Bearer tk" {
		t.Fatalf("body=%q header=%v", c.body, c.header)
	}
	// A restart has no state to speak of: its message says what happened.
	restart := notify.MarshalPayload(notify.Payload{Event: "restart", Monitor: "netwatch", State: domain.StateUnknown, Message: "no clean stop"})
	if err := n.Send(ctx, map[string]string{"server": hs.URL, "topic": "a"}, restart); err != nil || !strings.HasPrefix(c.body, "restart netwatch: no clean stop\n") {
		t.Fatalf("restart: %v %q", err, c.body)
	}
	if err := n.Send(ctx, map[string]string{"server": hs.URL}, payload()); err == nil {
		t.Fatal("no topic accepted")
	}
	bad, _ := recorder(t, 403)
	if err := n.Send(ctx, map[string]string{"server": bad.URL, "topic": "a"}, payload()); err == nil {
		t.Fatal("403 not reported")
	}
}

func TestSlackDiscordTelegram(t *testing.T) {
	ctx := context.Background()
	hs, c := recorder(t, 200)
	if err := notify.NewSlack().Send(ctx, map[string]string{"webhook_url": hs.URL}, payload()); err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(c.body), &m); err != nil || !strings.Contains(m["text"], "web") || !strings.Contains(m["text"], when) {
		t.Fatalf("slack body %q", c.body)
	}
	if err := notify.NewDiscord().Send(ctx, map[string]string{"webhook_url": hs.URL}, payload()); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(c.body), &m); err != nil || !strings.Contains(m["content"], "down") || !strings.Contains(m["content"], when) {
		t.Fatalf("discord body %q", c.body)
	}
	tg := notify.NewTelegram()
	tg.BaseURL = hs.URL
	if err := tg.Send(ctx, map[string]string{"bot_token": "123:abc", "chat_id": "42"}, payload()); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(c.body), &m); err != nil || m["chat_id"] != "42" || !strings.Contains(m["text"], "timeout") || !strings.Contains(m["text"], when) {
		t.Fatalf("telegram body %q", c.body)
	}
	if c.path != "/bot123:abc/sendMessage" {
		t.Fatalf("telegram path %s", c.path)
	}
	if err := tg.Send(ctx, map[string]string{"bot_token": "x"}, payload()); err == nil {
		t.Fatal("no chat_id accepted")
	}
	bad, _ := recorder(t, 401)
	tg.BaseURL = bad.URL
	if err := tg.Send(ctx, map[string]string{"bot_token": "x", "chat_id": "1"}, payload()); err == nil {
		t.Fatal("401 not reported")
	}
}

// fakeSMTP is a loopback SMTP server that takes one message.
type fakeSMTP struct {
	addr  string
	mu    sync.Mutex
	cmds  []string
	data  string
	done  chan struct{}
	stall bool
	took  chan struct{}
}

func startSMTP(t *testing.T, stall bool) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{addr: ln.Addr().String(), done: make(chan struct{}), stall: stall, took: make(chan struct{})}
	t.Cleanup(func() { _ = ln.Close(); <-f.done })
	go func() {
		defer close(f.done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		close(f.took)
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		r := bufio.NewReader(conn)
		if f.stall {
			_, _ = r.ReadString('\n') // wait for the client to hang up
			return
		}
		say := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
		say("220 localhost ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			f.mu.Lock()
			f.cmds = append(f.cmds, line)
			f.mu.Unlock()
			switch verb := strings.ToUpper(strings.Fields(line + " x")[0]); verb {
			case "EHLO":
				say("250-localhost")
				say("250 AUTH PLAIN")
			case "AUTH":
				say("235 ok")
			case "MAIL", "RCPT":
				say("250 ok")
			case "DATA":
				say("354 go")
				var b strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					b.WriteString(l)
				}
				f.mu.Lock()
				f.data = b.String()
				f.mu.Unlock()
				say("250 queued")
			case "QUIT":
				say("221 bye")
				return
			default:
				say("500 what")
			}
		}
	}()
	return f
}

func TestSMTPSendsMessage(t *testing.T) {
	f := startSMTP(t, false)
	p := notify.MarshalPayload(notify.Payload{Event: "open", Monitor: "web\r\nBcc: spy@example.net", State: domain.StateDown, Message: "line1\r\nline2",
		At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	err := notify.NewSMTP().Send(context.Background(), map[string]string{
		"smtp_host": f.addr, "from": "nw@example.com", "to": "ops@example.com",
		"smtp_user": "u", "smtp_password": "pw",
	}, p)
	if err != nil {
		t.Fatal(err)
	}
	<-f.done
	f.mu.Lock()
	defer f.mu.Unlock()
	joined := strings.Join(f.cmds, "\n")
	for _, want := range []string{"AUTH PLAIN", "MAIL FROM:<nw@example.com>", "RCPT TO:<ops@example.com>", "QUIT"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	if strings.Count(joined, "RCPT") != 1 {
		t.Fatalf("extra recipients: %q", joined)
	}
	head, body, _ := strings.Cut(f.data, "\r\n\r\n")
	if !strings.Contains(body, "line1  line2\r\n"+when) {
		t.Fatalf("body %q lacks the message or the time", body)
	}
	for _, want := range []string{"From: nw@example.com", "To: ops@example.com", "Date: ", "Subject: netwatch open web  Bcc: spy@example.net"} {
		if !strings.Contains(head, want) {
			t.Fatalf("header %q missing in:\n%s", want, head)
		}
	}
	for _, line := range strings.Split(head, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") {
			t.Fatalf("header injection: %q", line)
		}
	}
}

func TestSMTPRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	s := notify.NewSMTP()
	if err := s.Send(ctx, map[string]string{"smtp_host": "127.0.0.1"}, payload()); err == nil {
		t.Fatal("missing from/to accepted")
	}
	f := startSMTP(t, false)
	err := s.Send(ctx, map[string]string{"smtp_host": f.addr, "from": "nw@example.com", "to": "ops@example.com\r\nRCPT TO:<spy@example.net>"}, payload())
	if err == nil {
		t.Fatal("CR/LF in recipient accepted")
	}
	<-f.done
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(strings.Join(f.cmds, "\n"), "spy@") {
		t.Fatalf("injected recipient reached the server: %v", f.cmds)
	}
}

func TestSMTPCancelAndTimeoutEndTheExchange(t *testing.T) {
	params := func(f *fakeSMTP) map[string]string {
		return map[string]string{"smtp_host": f.addr, "from": "nw@example.com", "to": "ops@example.com"}
	}
	f := startSMTP(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- notify.NewSMTP().Send(ctx, params(f), payload()) }()
	<-f.took
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Send did not return after cancel")
	}
	<-f.done // the server saw the client hang up: nothing is left running

	f2 := startSMTP(t, true)
	s := &notify.SMTPNotifier{Timeout: 50 * time.Millisecond}
	if err := s.Send(context.Background(), params(f2), payload()); err == nil {
		t.Fatal("stalled server: want a timeout error")
	}
	<-f2.done
}
