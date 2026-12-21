package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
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
	Event      string            `json:"event"` // open|resolve
	IncidentID string            `json:"incident_id"`
	MonitorID  string            `json:"monitor_id"`
	Monitor    string            `json:"monitor_name"`
	State      domain.CheckState `json:"state"`
	Message    string            `json:"message,omitempty"`
	At         time.Time         `json:"at"`
}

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
	body := fmt.Sprintf("%s %s: %s", p.Event, p.Monitor, p.State)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/"+topic, strings.NewReader(body))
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
type SMTPNotifier struct{}

func NewSMTP() *SMTPNotifier { return &SMTPNotifier{} }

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
	msg := []byte(fmt.Sprintf("To: %s\r\nSubject: netwatch %s %s\r\n\r\n%s %s %s\r\n%s\r\n",
		safe(to), safe(p.Event), safe(p.Monitor), safe(p.Event), safe(p.Monitor), safe(string(p.State)), safe(p.Message)))
	addr := host
	if !strings.Contains(addr, ":") {
		addr += ":25"
	}
	var auth smtp.Auth
	if u := params["smtp_user"]; u != "" {
		auth = smtp.PlainAuth("", u, params["smtp_password"], strings.Split(host, ":")[0])
	}
	// smtp.SendMail is blocking; honor cancel by racing.
	errCh := make(chan error, 1)
	go func() { errCh <- smtp.SendMail(addr, auth, from, []string{to}, msg) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errCh:
		return err
	}
}

// SlackNotifier posts to an incoming webhook URL (params["webhook_url"]).
type SlackNotifier struct{ *WebhookNotifier }

func NewSlack() *SlackNotifier        { return &SlackNotifier{WebhookNotifier: NewWebhook()} }
func (s *SlackNotifier) Type() string { return "slack" }
func (s *SlackNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	var p Payload
	_ = json.Unmarshal(payload, &p)
	body, _ := json.Marshal(map[string]string{"text": fmt.Sprintf("*%s* `%s` %s — %s", p.Event, p.Monitor, p.State, p.Message)})
	return s.WebhookNotifier.Send(ctx, params, body)
}

// DiscordNotifier posts to a Discord webhook.
type DiscordNotifier struct{ *WebhookNotifier }

func NewDiscord() *DiscordNotifier      { return &DiscordNotifier{WebhookNotifier: NewWebhook()} }
func (d *DiscordNotifier) Type() string { return "discord" }
func (d *DiscordNotifier) Send(ctx context.Context, params map[string]string, payload []byte) error {
	var p Payload
	_ = json.Unmarshal(payload, &p)
	body, _ := json.Marshal(map[string]string{"content": fmt.Sprintf("**%s** `%s` %s — %s", p.Event, p.Monitor, p.State, p.Message)})
	return d.WebhookNotifier.Send(ctx, params, body)
}

// TelegramNotifier uses bot_token + chat_id.
type TelegramNotifier struct {
	Client *http.Client
}

func NewTelegram() *TelegramNotifier {
	return &TelegramNotifier{Client: &http.Client{Timeout: 15 * time.Second}}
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
	text := fmt.Sprintf("%s %s %s\n%s", p.Event, p.Monitor, p.State, p.Message)
	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", token)
	body, _ := json.Marshal(map[string]string{"chat_id": chat, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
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
