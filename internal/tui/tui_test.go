package tui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"netwatch/internal/app"
	"netwatch/internal/domain"
)

// sampleRows uses synthetic names and documentation addresses only.
func sampleRows() []app.StatusRow {
	return []app.StatusRow{
		{MonitorID: "mon-1", Name: "web-01", Type: "http", Target: "https://www.example.com/", State: domain.StateHealthy},
		{MonitorID: "mon-2", Name: "dns-01", Type: "dns", Target: "192.0.2.53", State: domain.StateDown, Paused: true},
		{MonitorID: "mon-3", Name: "v6-01", Type: "icmp", Target: "2001:db8::1", State: domain.StateDegraded, Maintenance: true, CollectorDegraded: true},
	}
}

// press builds the key press message bubbletea v2 sends for a key name.
func press(name string) tea.KeyPressMsg {
	switch name {
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	default:
		r, _ := utf8.DecodeRuneInString(name)
		return tea.KeyPressMsg{Code: r, Text: name}
	}
}

func update(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	nm, ok := next.(model)
	if !ok {
		t.Fatalf("Update returned %T, want model", next)
	}
	return nm, cmd
}

func withRows(t *testing.T, rows []app.StatusRow) model {
	t.Helper()
	m, _ := update(t, New("http://192.0.2.1:19850"), dataMsg{rows: rows})
	return m
}

func content(m model) string { return m.View().Content }

// seen is what the test server got.
type seen struct {
	method, uri, auth string
}

type reply struct {
	status int
	body   string
}

// newServer starts a loopback server. routes maps "METHOD /path" to a reply.
// Each request is recorded on the channel before the reply is written, so a
// finished command has always left its request there.
func newServer(t *testing.T, routes map[string]reply) (*httptest.Server, chan seen) {
	t.Helper()
	ch := make(chan seen, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch <- seen{method: r.Method, uri: r.RequestURI, auth: r.Header.Get("Authorization")}
		rep, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			rep = reply{http.StatusNotFound, ""}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func lastRequest(t *testing.T, ch chan seen) seen {
	t.Helper()
	select {
	case s := <-ch:
		return s
	default:
		t.Fatal("server got no request")
		return seen{}
	}
}

func rowsJSON(t *testing.T, rows []app.StatusRow) string {
	t.Helper()
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runData(t *testing.T, cmd tea.Cmd) dataMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("got nil command, want fetch")
	}
	msg, ok := cmd().(dataMsg)
	if !ok {
		t.Fatalf("command returned %T, want dataMsg", msg)
	}
	return msg
}

func runAction(t *testing.T, cmd tea.Cmd) actionMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("got nil command, want pause or resume")
	}
	msg, ok := cmd().(actionMsg)
	if !ok {
		t.Fatalf("command returned %T, want actionMsg", msg)
	}
	return msg
}

func TestNewDefaults(t *testing.T) {
	m := New("http://192.0.2.1:19850")
	if m.client == nil || m.client.Timeout != 5*time.Second {
		t.Fatalf("client = %+v, want a 5s timeout", m.client)
	}
	if m.width != 80 || m.height != 24 {
		t.Fatalf("size = %dx%d, want 80x24", m.width, m.height)
	}
	if m.token != "" {
		t.Fatalf("token = %q, want empty", m.token)
	}
}

func TestKeyStringsV2(t *testing.T) {
	// The Update switch matches on these strings.
	for _, name := range []string{"j", "k", "p", "r", "q", "/", "up", "down", "ctrl+c"} {
		if got := press(name).String(); got != name {
			t.Errorf("press(%q).String() = %q", name, got)
		}
	}
}

func TestWindowSize(t *testing.T) {
	m, cmd := update(t, New("http://192.0.2.1"), tea.WindowSizeMsg{Width: 40, Height: 12})
	if cmd != nil {
		t.Fatal("window size returned a command")
	}
	if m.width != 40 || m.height != 12 {
		t.Fatalf("size = %dx%d, want 40x12", m.width, m.height)
	}
	if !strings.Contains(content(m), "\n"+strings.Repeat("-", 40)+"\n") {
		t.Fatalf("no 40-wide rule in view:\n%s", content(m))
	}
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 200, Height: 50})
	if strings.Contains(content(m), strings.Repeat("-", 79)) {
		t.Fatal("rule is wider than 78")
	}
}

func TestViewBeforeData(t *testing.T) {
	v := New("http://192.0.2.1").View()
	if !v.AltScreen {
		t.Fatal("AltScreen is off")
	}
	for _, want := range []string{"netwatch status  updated never\n", "connected\n", "(no monitors", "j/k move  p pause/resume  / filter  r refresh  q quit"} {
		if !strings.Contains(v.Content, want) {
			t.Errorf("view lacks %q:\n%s", want, v.Content)
		}
	}
}

func TestDataRows(t *testing.T) {
	m := withRows(t, sampleRows())
	if m.err != "" || len(m.rows) != 3 || m.updated.IsZero() {
		t.Fatalf("err=%q rows=%d updated=%v", m.err, len(m.rows), m.updated)
	}
	out := content(m)
	for _, want := range []string{
		"> * web-01",
		"  ! dns-01",
		"  ~ v6-01",
		"https://www.example.c~", // 24 characters, cut to 22
		"192.0.2.53",
		"2001:db8::1",
		" P\n",
		" MC\n",
		"connected\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("view lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "updated never") || strings.Contains(out, "(no monitors") {
		t.Errorf("view after data:\n%s", out)
	}
}

func TestDataError(t *testing.T) {
	m := withRows(t, sampleRows())
	m, cmd := update(t, m, dataMsg{err: errors.New("connection refused")})
	if cmd != nil {
		t.Fatal("data error returned a command")
	}
	if m.err != "connection refused" {
		t.Fatalf("err = %q", m.err)
	}
	if len(m.rows) != 3 {
		t.Fatal("an error dropped the last rows")
	}
	out := content(m)
	if !strings.Contains(out, "DISCONNECTED: connection refused\n") || !strings.Contains(out, "web-01") {
		t.Fatalf("view:\n%s", out)
	}
	// The next good fetch clears the error.
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	if m.err != "" || strings.Contains(content(m), "DISCONNECTED") {
		t.Fatalf("error not cleared: %q", m.err)
	}
}

func TestCursorKeys(t *testing.T) {
	m := withRows(t, sampleRows())
	steps := []struct {
		key  string
		want int
	}{
		{"k", 0}, {"up", 0}, // clamp at the top
		{"j", 1}, {"down", 2},
		{"j", 2}, {"down", 2}, // clamp at the bottom
		{"k", 1}, {"up", 0},
	}
	for i, s := range steps {
		var cmd tea.Cmd
		m, cmd = update(t, m, press(s.key))
		if cmd != nil {
			t.Fatalf("step %d %q returned a command", i, s.key)
		}
		if m.cursor != s.want {
			t.Fatalf("step %d %q: cursor = %d, want %d", i, s.key, m.cursor, s.want)
		}
	}
}

func TestCursorKeysWithoutRows(t *testing.T) {
	m := New("http://192.0.2.1")
	for _, k := range []string{"j", "down", "k", "up"} {
		m, _ = update(t, m, press(k))
		if m.cursor != 0 {
			t.Fatalf("%q: cursor = %d", k, m.cursor)
		}
	}
}

func TestQuitKeys(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		_, cmd := update(t, withRows(t, sampleRows()), press(k))
		if cmd == nil {
			t.Fatalf("%q returned no command", k)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%q did not quit", k)
		}
	}
}

func TestUnknownKeyAndMsg(t *testing.T) {
	m := withRows(t, sampleRows())
	for _, msg := range []tea.Msg{press("x"), tea.KeyReleaseMsg{Code: 'q', Text: "q"}, struct{}{}} {
		next, cmd := update(t, m, msg)
		if cmd != nil || next.cursor != m.cursor || len(next.rows) != len(m.rows) {
			t.Fatalf("%T changed the model or returned a command", msg)
		}
	}
}

func TestTickRefetchesAndReschedules(t *testing.T) {
	_, cmd := update(t, New("http://192.0.2.1"), tickMsg(time.Time{}))
	if cmd == nil {
		t.Fatal("tick returned no command")
	}
	// Do not run the inner commands: one is the 2 s timer.
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("tick command = %T %v, want a batch of fetch and tick", batch, batch)
	}
}

func TestInitFetches(t *testing.T) {
	srv, ch := newServer(t, map[string]reply{
		"GET /api/v1/status": {200, rowsJSON(t, sampleRows())},
	})
	batch, ok := New(srv.URL).Init()().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("Init = %T %v, want a batch of fetch and tick", batch, batch)
	}
	msg := runData(t, batch[0])
	if msg.err != nil || len(msg.rows) != 3 {
		t.Fatalf("fetch = %+v", msg)
	}
	if s := lastRequest(t, ch); s.method != "GET" || s.uri != "/api/v1/status" {
		t.Fatalf("request = %+v", s)
	}
}

func TestCursorClampWhenRowsShrink(t *testing.T) {
	m := withRows(t, sampleRows())
	m, _ = update(t, m, press("j"))
	m, _ = update(t, m, press("j"))
	if m.cursor != 2 {
		t.Fatalf("cursor = %d, want 2", m.cursor)
	}
	m, _ = update(t, m, dataMsg{rows: sampleRows()[:1]})
	if m.cursor != 0 {
		t.Fatalf("after shrink to 1 row: cursor = %d, want 0", m.cursor)
	}

	// From the last of 3 rows straight to none: the cursor once went to -1
	// here, and no row was marked or selectable when rows came back.
	m = withRows(t, sampleRows())
	m, _ = update(t, m, press("j"))
	m, _ = update(t, m, press("j"))
	m, _ = update(t, m, dataMsg{rows: nil})
	if m.cursor != 0 {
		t.Fatalf("after shrink to 0 rows: cursor = %d, want 0", m.cursor)
	}
	// When rows come back, the first one is selected again.
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	if m.cursor != 0 || !strings.Contains(content(m), "> * web-01") {
		t.Fatalf("cursor = %d, view:\n%s", m.cursor, content(m))
	}
	if _, ok := m.selected(); !ok {
		t.Fatal("no row selected after rows came back")
	}
}

func manyRows(n int) []app.StatusRow {
	var rows []app.StatusRow
	for i := range n {
		id := string(rune('a' + i))
		rows = append(rows, app.StatusRow{
			MonitorID: domain.MonitorID("mon-" + id),
			Name:      "host-" + id,
			Type:      "icmp",
			Target:    "192.0.2." + string(rune('1'+i)),
			State:     domain.StateHealthy,
		})
	}
	return rows
}

func countRows(out string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, " host-") {
			n++
		}
	}
	return n
}

func TestMoreRowsLine(t *testing.T) {
	m := withRows(t, manyRows(8))
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 8}) // 8-6 = 2 rows, raised to 5
	out := content(m)
	if !strings.Contains(out, "… 3 more\n") || countRows(out) != 5 {
		t.Fatalf("height 8: rows=%d view:\n%s", countRows(out), out)
	}
	if strings.Contains(out, "host-f") {
		t.Fatal("row 6 drawn at height 8")
	}

	m, _ = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 30})
	out = content(m)
	if strings.Contains(out, "more\n") || countRows(out) != 8 {
		t.Fatalf("height 30: rows=%d view:\n%s", countRows(out), out)
	}
}

func TestViewScrollsToCursor(t *testing.T) {
	m := withRows(t, manyRows(8))
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 8})
	for range 7 {
		m, _ = update(t, m, press("j"))
	}
	out := content(m)
	if m.cursor != 7 || !strings.Contains(out, "> * host-h") {
		t.Fatalf("cursor %d not drawn:\n%s", m.cursor, out)
	}
	if countRows(out) != 5 || !strings.Contains(out, "… 3 more\n") || strings.Contains(out, "host-a") {
		t.Fatalf("scrolled view:\n%s", out)
	}
}

func TestFilter(t *testing.T) {
	m := withRows(t, sampleRows())
	m.filter = "DNS" // match is not case sensitive
	if f := m.filtered(); len(f) != 1 || f[0].Name != "dns-01" {
		t.Fatalf("filter by name = %+v", f)
	}
	m.filter = "2001:db8"
	if f := m.filtered(); len(f) != 1 || f[0].Name != "v6-01" {
		t.Fatalf("filter by target = %+v", f)
	}
	m.filter = "nothing-matches"
	if _, ok := m.selected(); ok {
		t.Fatal("selected a row with no match")
	}
	m, _ = update(t, m, press("/"))
	if m.filter != "" || !m.typing || len(m.filtered()) != 3 {
		t.Fatalf("slash did not start a new filter: %q typing=%v", m.filter, m.typing)
	}
}

func TestTypeFilter(t *testing.T) {
	m := withRows(t, sampleRows())
	m, _ = update(t, m, press("/"))
	for _, k := range []string{"d", "n", "q", "s"} { // q is text here, not quit
		var cmd tea.Cmd
		m, cmd = update(t, m, press(k))
		if cmd != nil {
			t.Fatalf("key %q while typing returned a command", k)
		}
	}
	m, _ = update(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m, _ = update(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.filter != "dn" || !strings.Contains(content(m), "filter: dn_") {
		t.Fatalf("typed filter = %q:\n%s", m.filter, content(m))
	}
	m, _ = update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.typing || m.filter != "dn" {
		t.Fatalf("enter: typing=%v filter=%q", m.typing, m.filter)
	}
	if f := m.filtered(); len(f) != 1 || f[0].Name != "dns-01" {
		t.Fatalf("filtered = %+v", f)
	}
	if !strings.Contains(content(m), "filter: dn ") {
		t.Fatalf("kept filter not shown:\n%s", content(m))
	}
	m, _ = update(t, m, press("/"))
	m, _ = update(t, m, press("x"))
	m, _ = update(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.typing || m.filter != "" || len(m.filtered()) != 3 {
		t.Fatalf("esc: typing=%v filter=%q", m.typing, m.filter)
	}
	m, _ = update(t, m, press("/"))
	if _, cmd := update(t, m, press("ctrl+c")); cmd == nil {
		t.Fatal("ctrl+c while typing did not quit")
	}
}

func TestTrunc(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"web-01", 16, "web-01"},
		{"exactly-16-chars", 16, "exactly-16-chars"},
		{"a-name-that-is-too-long", 16, "a-name-that-is-~"},
		{"https://www.example.com/a/long/path", 22, "https://www.example.c~"},
		{"ünïcödé-ünïcödé-ü", 16, "ünïcödé-ünïcödé~"},
	}
	for _, c := range cases {
		got := trunc(c.in, c.n)
		if got != c.want {
			t.Errorf("trunc(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("trunc(%q, %d) is not valid UTF-8", c.in, c.n)
		}
		if n := utf8.RuneCountInString(got); n > c.n {
			t.Errorf("trunc(%q, %d) has %d characters", c.in, c.n, n)
		}
	}
}

func TestStateSym(t *testing.T) {
	cases := map[string]string{
		string(domain.StateHealthy):  "*",
		string(domain.StateDegraded): "~",
		string(domain.StateDown):     "!",
		string(domain.StateStale):    "?",
		string(domain.StateUnknown):  ".",
		"":                           ".",
		"something-else":             ".",
	}
	for in, want := range cases {
		if got := stateSym(in); got != want {
			t.Errorf("stateSym(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFetchSendsTokenAndDecodesRows(t *testing.T) {
	srv, ch := newServer(t, map[string]reply{
		"GET /api/v1/status": {200, rowsJSON(t, sampleRows())},
	})
	m := New(srv.URL + "/") // a trailing slash must not double up
	m.token = "nw_test-token"
	m, cmd := update(t, m, press("r"))
	msg := runData(t, cmd)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	if len(msg.rows) != 3 || msg.rows[1].Name != "dns-01" || !msg.rows[1].Paused {
		t.Fatalf("rows = %+v", msg.rows)
	}
	s := lastRequest(t, ch)
	if s.method != "GET" || s.uri != "/api/v1/status" || s.auth != "Bearer nw_test-token" {
		t.Fatalf("request = %+v", s)
	}
	m, _ = update(t, m, msg)
	if len(m.rows) != 3 {
		t.Fatal("rows not stored")
	}
}

func TestFetchWithoutToken(t *testing.T) {
	srv, ch := newServer(t, map[string]reply{"GET /api/v1/status": {200, "[]"}})
	msg := runData(t, New(srv.URL).fetch())
	if msg.err != nil || len(msg.rows) != 0 {
		t.Fatalf("fetch = %+v", msg)
	}
	if s := lastRequest(t, ch); s.auth != "" {
		t.Fatalf("sent Authorization %q with no token", s.auth)
	}
}

func TestFetchErrors(t *testing.T) {
	cases := []struct {
		name string
		rep  reply
		want string
	}{
		{"unauthorized", reply{401, `{"error":"unauthorized"}`}, "401 Unauthorized: unauthorized"},
		{"server error, no body", reply{500, ""}, "500 Internal Server Error"},
		{"bad json", reply{200, "not json"}, "invalid character"},
		{"object, not list", reply{200, `{"ok":"true"}`}, "cannot unmarshal object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := newServer(t, map[string]reply{"GET /api/v1/status": c.rep})
			m := New(srv.URL)
			msg := runData(t, m.fetch())
			if msg.err == nil || !strings.Contains(msg.err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", msg.err, c.want)
			}
			m, _ = update(t, m, msg)
			if !strings.Contains(content(m), "DISCONNECTED: ") {
				t.Fatalf("view:\n%s", content(m))
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchTransportError(t *testing.T) {
	m := New("http://192.0.2.1:19850")
	m.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connect: connection refused")
	})}
	msg := runData(t, m.fetch())
	if msg.err == nil || !strings.Contains(msg.err.Error(), "connection refused") {
		t.Fatalf("err = %v", msg.err)
	}
}

func TestBadBaseURL(t *testing.T) {
	m := New("http://bad host.example.com")
	if msg := runData(t, m.fetch()); msg.err == nil {
		t.Fatal("fetch with a bad URL gave no error")
	}
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	m, cmd := update(t, m, press("p"))
	if msg := runAction(t, cmd); msg.err == nil {
		t.Fatal("pause with a bad URL gave no error")
	}
}

func TestPauseThenRefetch(t *testing.T) {
	srv, ch := newServer(t, map[string]reply{
		"POST /api/v1/monitors/mon-1/pause": {200, `{"ok":"true"}`},
		"GET /api/v1/status":                {200, rowsJSON(t, sampleRows())},
	})
	m := New(srv.URL)
	m.token = "nw_test-token"
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	m, cmd := update(t, m, press("p"))
	act := runAction(t, cmd)
	if act.err != nil {
		t.Fatal(act.err)
	}
	s := lastRequest(t, ch)
	if s.method != "POST" || s.uri != "/api/v1/monitors/mon-1/pause" || s.auth != "Bearer nw_test-token" {
		t.Fatalf("request = %+v", s)
	}
	// A good result refetches the status.
	m, cmd = update(t, m, act)
	if m.actErr != "" {
		t.Fatalf("actErr = %q", m.actErr)
	}
	if msg := runData(t, cmd); msg.err != nil {
		t.Fatal(msg.err)
	}
	if s := lastRequest(t, ch); s.method != "GET" || s.uri != "/api/v1/status" {
		t.Fatalf("refetch = %+v", s)
	}
}

func TestResumePausedRow(t *testing.T) {
	srv, ch := newServer(t, map[string]reply{
		"POST /api/v1/monitors/mon-2/resume": {200, `{"ok":"true"}`},
	})
	m := New(srv.URL)
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	m, _ = update(t, m, press("j")) // dns-01 is paused
	_, cmd := update(t, m, press("p"))
	if act := runAction(t, cmd); act.err != nil {
		t.Fatal(act.err)
	}
	if s := lastRequest(t, ch); s.method != "POST" || s.uri != "/api/v1/monitors/mon-2/resume" {
		t.Fatalf("request = %+v", s)
	}
}

func TestPauseEscapesMonitorID(t *testing.T) {
	srv, ch := newServer(t, nil)
	m := New(srv.URL)
	m, _ = update(t, m, dataMsg{rows: []app.StatusRow{{MonitorID: "a/b c", Name: "odd-id"}}})
	_, cmd := update(t, m, press("p"))
	runAction(t, cmd) // the server answers 404; only the path matters here
	if s := lastRequest(t, ch); s.uri != "/api/v1/monitors/a%2Fb%20c/pause" {
		t.Fatalf("uri = %q", s.uri)
	}
}

func TestPauseFailureIsShown(t *testing.T) {
	srv, _ := newServer(t, map[string]reply{
		"POST /api/v1/monitors/mon-1/pause": {400, `{"error":"monitor not found"}`},
	})
	m := New(srv.URL)
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	m, cmd := update(t, m, press("p"))
	act := runAction(t, cmd)
	want := "pause web-01: 400 Bad Request: monitor not found"
	if act.err == nil || act.err.Error() != want {
		t.Fatalf("err = %v, want %q", act.err, want)
	}
	m, cmd = update(t, m, act)
	if cmd != nil {
		t.Fatal("a failed pause refetched")
	}
	if !strings.Contains(content(m), "connected  FAILED: "+want+"\n") {
		t.Fatalf("view:\n%s", content(m))
	}
	// A good fetch keeps the failure on screen; the next p clears it.
	m, _ = update(t, m, dataMsg{rows: sampleRows()})
	if m.actErr == "" {
		t.Fatal("a fetch cleared the pause failure")
	}
	m, _ = update(t, m, press("p"))
	if m.actErr != "" || strings.Contains(content(m), "FAILED") {
		t.Fatalf("p did not clear the failure: %q", m.actErr)
	}
}

func TestDisconnectedWinsOverPauseFailure(t *testing.T) {
	m := withRows(t, sampleRows())
	m.actErr = "pause web-01: 400 Bad Request"
	m, _ = update(t, m, dataMsg{err: errors.New("connection refused")})
	out := content(m)
	if !strings.Contains(out, "DISCONNECTED: connection refused\n") || strings.Contains(out, "FAILED") {
		t.Fatalf("view:\n%s", out)
	}
}

func TestPauseWithoutRows(t *testing.T) {
	_, cmd := update(t, New("http://192.0.2.1"), press("p"))
	if cmd != nil {
		t.Fatal("p with no rows returned a command")
	}
}
