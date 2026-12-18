package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"netwatch/internal/app"
	"netwatch/internal/buildinfo"
)

type model struct {
	base    string
	rows    []app.StatusRow
	cursor  int
	filter  string
	err     string
	width   int
	height  int
	updated time.Time
}

type tickMsg time.Time
type dataMsg struct {
	rows []app.StatusRow
	err  error
}

func New(base string) model {
	return model{base: base, width: 80, height: 24}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.fetch(), tick())
}

func tick() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) fetch() tea.Cmd {
	base := m.base
	return func() tea.Msg {
		resp, err := http.Get(strings.TrimRight(base, "/") + "/api/v1/status")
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
			if m.cursor >= len(m.rows) && m.cursor > 0 {
				m.cursor = len(m.rows) - 1
			}
		}
	case tea.KeyMsg:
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
				action := "pause"
				if row.Paused {
					action = "resume"
				}
				_, _ = http.Post(strings.TrimRight(m.base, "/")+"/api/v1/monitors/"+string(row.MonitorID)+"/"+action, "application/json", nil)
				return m, m.fetch()
			}
		case "/":
			// minimal: clear filter on second slash; typing deferred for M1
			m.filter = ""
		}
	}
	return m, nil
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

func (m model) View() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s status  updated %s\n", buildinfo.Name, m.updated.Format(time.RFC3339))
	if m.err != "" {
		fmt.Fprintf(&b, "DISCONNECTED: %s\n", m.err)
	} else {
		b.WriteString("connected\n")
	}
	b.WriteString(strings.Repeat("-", min(m.width, 78)) + "\n")
	f := m.filtered()
	if len(f) == 0 {
		b.WriteString("(no monitors — use CLI add)\n")
	}
	maxRows := m.height - 6
	if maxRows < 5 {
		maxRows = 5
	}
	for i, r := range f {
		if i >= maxRows {
			fmt.Fprintf(&b, "… %d more\n", len(f)-maxRows)
			break
		}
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
	b.WriteString(strings.Repeat("-", min(m.width, 78)) + "\n")
	b.WriteString("j/k move  p pause/resume  r refresh  q quit\n")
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

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "~"
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Run launches the TUI.
func Run(base string) error {
	if base == "" {
		base = "http://" + buildinfo.DefaultHTTPAddr
	}
	p := tea.NewProgram(New(base), tea.WithAltScreen())
	_, err := p.Run()
	return err
}

// Ensure we can detect non-TTY.
func IsTerminal() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
