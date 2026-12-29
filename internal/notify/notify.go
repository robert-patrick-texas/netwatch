package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strings"
	"time"

	"netwatch/internal/domain"
)

// Notifier delivers a notification payload.
type Notifier interface {
	Type() string
	Send(ctx context.Context, params map[string]string, payload []byte) error
}

// Registry of notifiers by type.
type Registry struct {
	byType map[string]Notifier
}

func NewRegistry(ns ...Notifier) *Registry {
	r := &Registry{byType: make(map[string]Notifier)}
	for _, n := range ns {
		r.byType[n.Type()] = n
	}
	return r
}

func (r *Registry) Get(t string) (Notifier, error) {
	n, ok := r.byType[t]
	if !ok {
		return nil, fmt.Errorf("unknown notifier %q", t)
	}
	return n, nil
}

// Payload is the shared JSON body for all channels.
type Payload struct {
	Event      string            `json:"event"` // open|resolve|restart
	IncidentID string            `json:"incident_id"`
	MonitorID  string            `json:"monitor_id"`
	Monitor    string            `json:"monitor_name"`
	State      domain.CheckState `json:"state"`
	Message    string            `json:"message,omitempty"`
	At         time.Time         `json:"at"`
}

// when is the time of the event, for the channels that send text. A notice can
// be late: the result may have waited until the database was back.
func (p Payload) when() string { return p.At.UTC().Format("2006-01-02 15:04:05 UTC") }

func MarshalPayload(p Payload) []byte {
	b, _ := json.Marshal(p)
	return b
}

// WebhookNotifier POSTs JSON to params["url"].
type WebhookNotifier struct {
	Client *http.Client
}

func NewWebhook() *WebhookNotifier {
	return &WebhookNotifier{Client: &http.Client{Timeout: 15 * time.Second}}
}

func (w *WebhookNotifier) Type() string { return "webhook" }

func (w *WebhookNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	url := params["url"]
	if url == "" {
		url = params["webhook_url"]
	}
	if url == "" {
		return fmt.Errorf("webhook url required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if t := params["token"]; t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := w.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook status %d", resp.StatusCode)
	}
	return nil
}

// NtfyNotifier posts to an ntfy.sh-compatible topic.
type NtfyNotifier struct {
	Client *http.Client
}

func NewNtfy() *NtfyNotifier {
	return &NtfyNotifier{Client: &http.Client{Timeout: 15 * time.Second}}
}

func (n *NtfyNotifier) Type() string { return "ntfy" }

func (n *NtfyNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	base := params["server"]
	if base == "" {
		base = "https://ntfy.sh"
	}
	topic := params["topic"]
	if topic == "" {
		return fmt.Errorf("ntfy topic required")
	}
	var p Payload
	_ = json.Unmarshal(payload, &p)
	// Anyone can read a topic of a public server, and a message can name a
	// target. That of a restart does not, and says what happened.
	what := string(p.State)
	if p.Event == "restart" {
		what = p.Message
	}
	body := fmt.Sprintf("%s %s: %s\n%s", p.Event, p.Monitor, what, p.when())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/"+url.PathEscape(topic), strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Title", "netwatch")
	if t := params["token"]; t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := n.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy status %d", resp.StatusCode)
	}
	return nil
}

// SMTPNotifier sends a plain email (optional; used when smtp_host set).
// It uses STARTTLS when the server offers it. Timeout caps the whole
// exchange (default 30s).
type SMTPNotifier struct {
	Timeout time.Duration
	// TLSConfig is used for STARTTLS; nil means verify against the host name.
	TLSConfig *tls.Config
}

func NewSMTP() *SMTPNotifier { return &SMTPNotifier{Timeout: 30 * time.Second} }

func (s *SMTPNotifier) Type() string { return "smtp" }

func (s *SMTPNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	host := params["smtp_host"]
	from := params["from"]
	to := params["to"]
	if host == "" || from == "" || to == "" {
		return fmt.Errorf("smtp_host, from, to required")
	}
	var p Payload
	_ = json.Unmarshal(payload, &p)
	safe := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' {
				return ' '
			}
			return r
		}, s)
	}
	msg := []byte(fmt.Sprintf("From: %s\r\nTo: %s\r\nDate: %s\r\nSubject: netwatch %s %s\r\n"+
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s %s %s\r\n%s\r\n%s\r\n",
		safe(from), safe(to), time.Now().Format(time.RFC1123Z), safe(p.Event), safe(p.Monitor),
		safe(p.Event), safe(p.Monitor), safe(string(p.State)), safe(p.Message), p.when()))
	addr := host
	if !strings.Contains(addr, ":") {
		addr += ":25"
	}
	hostOnly := strings.Split(host, ":")[0]
	var auth smtp.Auth
	if u := params["smtp_user"]; u != "" {
		auth = smtp.PlainAuth("", u, params["smtp_password"], hostOnly)
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	// A deadline on the connection ends a stalled server; closing the
	// connection on cancel ends the exchange at once. No goroutine outlives Send.
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	err = s.exchange(conn, hostOnly, auth, from, to, msg)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *SMTPNotifier) exchange(conn net.Conn, host string, auth smtp.Auth, from, to string, msg []byte) error {
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		cfg := s.TLSConfig
		if cfg == nil {
			cfg = &tls.Config{ServerName: host}
		}
		if err := c.StartTLS(cfg); err != nil {
			return err
		}
	}
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// SlackNotifier posts to an incoming webhook URL (params["webhook_url"]).
type SlackNotifier struct{ *WebhookNotifier }

func NewSlack() *SlackNotifier        { return &SlackNotifier{WebhookNotifier: NewWebhook()} }
func (s *SlackNotifier) Type() string { return "slack" }
func (s *SlackNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	var p Payload
	_ = json.Unmarshal(payload, &p)
	body, _ := json.Marshal(map[string]string{"text": fmt.Sprintf("*%s* `%s` %s — %s\n%s", p.Event, p.Monitor, p.State, p.Message, p.when())})
	return s.WebhookNotifier.Send(ctx, params, body)
}

// DiscordNotifier posts to a Discord webhook.
type DiscordNotifier struct{ *WebhookNotifier }

func NewDiscord() *DiscordNotifier      { return &DiscordNotifier{WebhookNotifier: NewWebhook()} }
func (d *DiscordNotifier) Type() string { return "discord" }
func (d *DiscordNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	var p Payload
	_ = json.Unmarshal(payload, &p)
	body, _ := json.Marshal(map[string]string{"content": fmt.Sprintf("**%s** `%s` %s — %s\n%s", p.Event, p.Monitor, p.State, p.Message, p.when())})
	return d.WebhookNotifier.Send(ctx, params, body)
}

// TelegramNotifier uses bot_token + chat_id.
type TelegramNotifier struct {
	Client *http.Client
	// BaseURL is the Bot API root (default https://api.telegram.org).
	BaseURL string
}

func NewTelegram() *TelegramNotifier {
	return &TelegramNotifier{Client: &http.Client{Timeout: 15 * time.Second}, BaseURL: "https://api.telegram.org"}
}
func (t *TelegramNotifier) Type() string { return "telegram" }
func (t *TelegramNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	token := params["bot_token"]
	chat := params["chat_id"]
	if token == "" || chat == "" {
		return fmt.Errorf("bot_token and chat_id required")
	}
	var p Payload
	_ = json.Unmarshal(payload, &p)
	text := fmt.Sprintf("%s %s %s\n%s\n%s", p.Event, p.Monitor, p.State, p.Message, p.when())
	base := t.BaseURL
	if base == "" {
		base = "https://api.telegram.org"
	}
	endpoint := strings.TrimRight(base, "/") + "/bot" + url.PathEscape(token) + "/sendMessage"
	body, _ := json.Marshal(map[string]string{"chat_id": chat, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("telegram status %d", resp.StatusCode)
	}
	return nil
}
