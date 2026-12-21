package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"netwatch/internal/app"
	"netwatch/internal/buildinfo"
)

type model struct {
	base    string
	token   string // bearer token sent to the API; empty sends none
	client  *http.Client
	rows    []app.StatusRow
	cursor  int
	filter  string
	typing  bool   // the filter is being typed
	err     string // last fetch error, shown as DISCONNECTED
	actErr  string // last pause or resume error
	width   int
	height  int
	updated time.Time
}

type tickMsg time.Time
type dataMsg struct {
	rows []app.StatusRow
	err  error
}

// actionMsg is the result of a pause or resume request.
type actionMsg struct {
	err error
}

func New(base string) model {
	return model{
		base:   base,
		client: &http.Client{Timeout: 5 * time.Second},
		width:  80,
		height: 24,
	}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.fetch(), tick())
}

func tick() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// request sends one API request. It returns an error for a status other than 2xx.
func (m model) request(method, path string) (*http.Response, error) {
	req, err := http.NewRequest(method, strings.TrimRight(m.base, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	if m.token != "" {
		req.Header.Set("Authorization", "Bearer "+m.token)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		var body struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body)
		if body.Error != "" {
			return nil, fmt.Errorf("%s: %s", resp.Status, body.Error)
		}
		return nil, errors.New(resp.Status)
	}
	return resp, nil
}

func (m model) fetch() tea.Cmd {
	return func() tea.Msg {
		resp, err := m.request(http.MethodGet, "/api/v1/status")
		if err != nil {
			return dataMsg{err: err}
		}
		defer resp.Body.Close()
		var rows []app.StatusRow
		if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
			return dataMsg{err: err}
		}
		return dataMsg{rows: rows}
	}
}

// togglePause pauses a running monitor or resumes a paused one.
func (m model) togglePause(row app.StatusRow) tea.Cmd {
	action := "pause"
	if row.Paused {
		action = "resume"
	}
	path := "/api/v1/monitors/" + url.PathEscape(string(row.MonitorID)) + "/" + action
	return func() tea.Msg {
		resp, err := m.request(http.MethodPost, path)
		if err != nil {
			return actionMsg{err: fmt.Errorf("%s %s: %w", action, row.Name, err)}
		}
		resp.Body.Close()
		return actionMsg{}
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		return m, tea.Batch(m.fetch(), tick())
	case dataMsg:
		if msg.err != nil {
			m.err = msg.err.Error()
		} else {
			m.err = ""
			m.rows = msg.rows
			m.updated = time.Now().UTC()
			if n := len(m.filtered()); m.cursor >= n {
				m.cursor = max(n-1, 0)
			}
		}
	case actionMsg:
		if msg.err != nil {
			m.actErr = msg.err.Error()
			return m, nil
		}
		return m, m.fetch()
	case tea.KeyPressMsg:
		if m.typing && msg.String() != "ctrl+c" {
			return m.typeFilter(msg), nil
		}
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "j", "down":
			if m.cursor < len(m.filtered())-1 {
				m.cursor++
			}
		case "k", "up":
			if m.cursor > 0 {
				m.cursor--
			}
		case "r":
			return m, m.fetch()
		case "p":
			if row, ok := m.selected(); ok {
				m.actErr = ""
				return m, m.togglePause(row)
			}
		case "/":
			m.typing, m.filter, m.cursor = true, "", 0
		}
	}
	return m, nil
}

// typeFilter edits the filter while it is typed: Enter keeps it, Esc clears
// it, and Backspace deletes the last character.
func (m model) typeFilter(msg tea.KeyPressMsg) model {
	switch msg.Code {
	case tea.KeyEnter:
		m.typing = false
	case tea.KeyEscape:
		m.typing, m.filter = false, ""
	case tea.KeyBackspace:
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
		}
	default:
		m.filter += msg.Text
	}
	m.cursor = 0
	return m
}

func (m model) filtered() []app.StatusRow {
	if m.filter == "" {
		return m.rows
	}
	var out []app.StatusRow
	q := strings.ToLower(m.filter)
	for _, r := range m.rows {
		if strings.Contains(strings.ToLower(r.Name), q) || strings.Contains(strings.ToLower(r.Target), q) {
			out = append(out, r)
		}
	}
	return out
}

func (m model) selected() (app.StatusRow, bool) {
	f := m.filtered()
	if m.cursor < 0 || m.cursor >= len(f) {
		return app.StatusRow{}, false
	}
	return f[m.cursor], true
}

func (m model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m model) render() string {
	var b strings.Builder
	updated := "never"
	if !m.updated.IsZero() {
		updated = m.updated.Format(time.RFC3339)
	}
	fmt.Fprintf(&b, "%s status  updated %s\n", buildinfo.Name, updated)
	switch {
	case m.err != "":
		fmt.Fprintf(&b, "DISCONNECTED: %s\n", m.err)
	case m.actErr != "":
		fmt.Fprintf(&b, "connected  FAILED: %s\n", m.actErr)
	default:
		b.WriteString("connected\n")
	}
	b.WriteString(strings.Repeat("-", min(m.width, 78)) + "\n")
	f := m.filtered()
	if len(f) == 0 {
		b.WriteString("(no monitors — use CLI add)\n")
	}
	maxRows := max(m.height-6, 5)
	// Scroll so the cursor row is always drawn.
	start := 0
	if m.cursor >= maxRows {
		start = m.cursor - maxRows + 1
	}
	end := min(len(f), start+maxRows)
	for i := start; i < end; i++ {
		r := f[i]
		cur := " "
		if i == m.cursor {
			cur = ">"
		}
		sym := stateSym(string(r.State))
		flags := ""
		if r.Paused {
			flags += "P"
		}
		if r.Maintenance {
			flags += "M"
		}
		if r.CollectorDegraded {
			flags += "C"
		}
		fmt.Fprintf(&b, "%s %s %-16s %-5s %-22s %-8s %s\n",
			cur, sym, trunc(r.Name, 16), r.Type, trunc(r.Target, 22), r.State, flags)
	}
	if hidden := len(f) - (end - start); hidden > 0 {
		fmt.Fprintf(&b, "… %d more\n", hidden)
	}
	b.WriteString(strings.Repeat("-", min(m.width, 78)) + "\n")
	switch {
	case m.typing:
		fmt.Fprintf(&b, "filter: %s_  enter keep  esc clear\n", m.filter)
	case m.filter != "":
		fmt.Fprintf(&b, "filter: %s  j/k move  p pause/resume  / new filter  r refresh  q quit\n", m.filter)
	default:
		b.WriteString("j/k move  p pause/resume  / filter  r refresh  q quit\n")
	}
	return b.String()
}

func stateSym(s string) string {
	switch s {
	case "healthy":
		return "*"
	case "degraded":
		return "~"
	case "down":
		return "!"
	case "stale":
		return "?"
	default:
		return "."
	}
}

// trunc cuts s to n characters (runes, not bytes) and marks the cut with "~".
func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "~"
}

// Run launches the TUI. It sends NETWATCH_TOKEN, when set, as a bearer token.
func Run(base string) error {
	if base == "" {
		base = "http://" + buildinfo.DefaultHTTPAddr
	}
	m := New(base)
	m.token = os.Getenv("NETWATCH_TOKEN")
	if sock := os.Getenv("NETWATCH_SOCK"); sock != "" {
		m = m.withSocket(sock)
	}
	_, err := tea.NewProgram(m).Run()
	return err
}

// withSocket sends every request over the Unix socket at sock, as the CLI
// does when NETWATCH_SOCK is set.
func (m model) withSocket(sock string) model {
	m.base = "http://netwatch.sock"
	m.client = &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
	return m
}
