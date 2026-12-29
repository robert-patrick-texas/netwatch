package domain

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

var base = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

func ob(i int, o Outcome) Observation {
	return Observation{MonitorID: "m1", FinishedAt: base.Add(time.Duration(i) * time.Minute), Outcome: o}
}

func TestApplyObservationFromUnknown(t *testing.T) {
	var s AlertState
	// Fails below the threshold leave a new monitor unknown.
	for i := 0; i < 2; i++ {
		s = ApplyObservation(s, ob(i, OutcomeTimeout), 3, 2)
		if s.State != StateUnknown {
			t.Fatalf("after %d timeouts: %s", i+1, s.State)
		}
	}
	s = ApplyObservation(s, ob(2, OutcomeError), 3, 2)
	if s.State != StateDown || s.ConsecutiveFail != 3 {
		t.Fatalf("timeout and error count as failures: %+v", s)
	}
	if s.LastOutcome != OutcomeError || !s.LastAt.Equal(base.Add(2*time.Minute)) || s.MonitorID != "m1" {
		t.Fatalf("bookkeeping: %+v", s)
	}
	// A first OK makes an unknown monitor healthy at once.
	var fresh AlertState
	fresh = ApplyObservation(fresh, ob(0, OutcomeOK), 3, 2)
	if fresh.State != StateHealthy {
		t.Fatalf("first OK: %s", fresh.State)
	}
}

func TestApplyObservationDefaultsAndRecover(t *testing.T) {
	s := AlertState{State: StateHealthy}
	for i := 0; i < DefaultFailThreshold; i++ {
		s = ApplyObservation(s, ob(i, OutcomeFail), 0, 0)
	}
	if s.State != StateDown {
		t.Fatalf("default fail threshold: %s", s.State)
	}
	// A fail between OKs restarts the recover count.
	s = ApplyObservation(s, ob(3, OutcomeOK), 0, 0)
	s = ApplyObservation(s, ob(4, OutcomeFail), 0, 0)
	s = ApplyObservation(s, ob(5, OutcomeOK), 0, 0)
	if s.State != StateDown {
		t.Fatalf("recover count must restart: %s", s.State)
	}
	s = ApplyObservation(s, ob(6, OutcomeOK), 0, 0)
	if s.State != StateHealthy {
		t.Fatalf("default recover threshold: %s", s.State)
	}
	// Recover threshold 1: one OK is enough.
	d := AlertState{State: StateDown}
	if d = ApplyObservation(d, ob(0, OutcomeOK), 3, 1); d.State != StateHealthy {
		t.Fatalf("recover 1: %s", d.State)
	}
}

func TestApplyObservationDegraded(t *testing.T) {
	// Degraded while down stays down and resets both counters.
	s := AlertState{State: StateDown, ConsecutiveOK: 1, ConsecutiveFail: 4}
	s = ApplyObservation(s, ob(0, OutcomeDegraded), 3, 2)
	if s.State != StateDown || s.ConsecutiveOK != 0 || s.ConsecutiveFail != 0 {
		t.Fatalf("%+v", s)
	}
	// Degraded then OK: healthy.
	s = ApplyObservation(AlertState{}, ob(0, OutcomeDegraded), 3, 2)
	if s.State != StateDegraded {
		t.Fatalf("unknown→degraded: %s", s.State)
	}
	s = ApplyObservation(s, ob(1, OutcomeOK), 3, 2)
	if s.State != StateHealthy {
		t.Fatalf("degraded→healthy: %s", s.State)
	}
}

func TestMarkStale(t *testing.T) {
	now := base.Add(10 * time.Minute)
	if s := MarkStale(AlertState{State: StateHealthy}, now, time.Minute); s.State != StateUnknown {
		t.Fatalf("never observed: %s", s.State)
	}
	old := AlertState{State: StateDown, LastAt: now.Add(-3 * time.Minute)}
	if s := MarkStale(old, now, 2*time.Minute); s.State != StateStale {
		t.Fatalf("old: %s", s.State)
	}
	edge := AlertState{State: StateHealthy, LastAt: now.Add(-2 * time.Minute)}
	if s := MarkStale(edge, now, 2*time.Minute); s.State != StateHealthy {
		t.Fatalf("exactly stale_after is not stale yet: %s", s.State)
	}
	unk := AlertState{State: StateUnknown, LastAt: now.Add(-time.Hour)}
	if s := MarkStale(unk, now, time.Minute); s.State != StateUnknown {
		t.Fatalf("unknown stays unknown: %s", s.State)
	}
}

func TestRoles(t *testing.T) {
	cases := []struct {
		r                  Role
		read, write, admin bool
	}{
		{RoleViewer, true, false, false},
		{RoleOperator, true, true, false},
		{RoleAdmin, true, true, true},
		{Role(""), false, false, false},
		{Role("root"), false, false, false},
	}
	for _, c := range cases {
		if c.r.CanRead() != c.read || c.r.CanWrite() != c.write || c.r.CanAdmin() != c.admin {
			t.Errorf("role %q: read=%v write=%v admin=%v", c.r, c.r.CanRead(), c.r.CanWrite(), c.r.CanAdmin())
		}
	}
}

func TestRedactSecrets(t *testing.T) {
	if RedactSecrets(nil) != nil {
		t.Fatal("nil in, nil out")
	}
	in := map[string]string{
		"password": "p", "Token": "t", "my_api_key": "k", "url": "https://example.com/hook",
		"header": "X-Api-Key: k", "body": "{}", "client_secret": "s", "smtp_password": "p",
		"method": "GET", "expect_status": "200", "qtype": "A",
	}
	out := RedactSecrets(in)
	for _, k := range []string{"password", "Token", "my_api_key", "url", "header", "body", "client_secret", "smtp_password"} {
		if out[k] != "***" {
			t.Errorf("%s not redacted: %q", k, out[k])
		}
	}
	for _, k := range []string{"method", "expect_status", "qtype"} {
		if out[k] != in[k] {
			t.Errorf("%s changed: %q", k, out[k])
		}
	}
	if in["password"] != "p" {
		t.Fatal("input map was changed")
	}
}

func TestNewID(t *testing.T) {
	hex32 := regexp.MustCompile("^[0-9a-f]{32}$")
	seen := map[ID]bool{}
	for i := 0; i < 100; i++ {
		id := NewID()
		if !hex32.MatchString(string(id)) {
			t.Fatalf("id %q is not 32 hex digits", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
	var zero ID
	if !zero.IsZero() || NewID().IsZero() || ID("x").String() != "x" {
		t.Fatal("IsZero/String")
	}
	// The first 12 hex digits hold the time in milliseconds.
	before := time.Now().UnixMilli()
	id := NewID()
	var ms int64
	for _, c := range id[:12] {
		ms = ms*16 + int64(strings.IndexRune("0123456789abcdef", c))
	}
	if ms < before || ms > time.Now().UnixMilli() {
		t.Fatalf("time prefix %d outside [%d, now]", ms, before)
	}
}

func TestCheckInterval(t *testing.T) {
	for _, d := range append([]time.Duration{0, DefaultInterval}, AllowedIntervals...) {
		if err := CheckInterval(d); err != nil {
			t.Error(err)
		}
	}
	for _, d := range []time.Duration{-time.Second, time.Second, 20 * time.Second, time.Hour} {
		if CheckInterval(d) == nil {
			t.Errorf("%v must be refused", d)
		}
	}
}

func TestAvailabilityReportJSON(t *testing.T) {
	r := AvailabilityReport{UpNs: 3, DownNs: 1, Availability: 0.75, SLATier: "<99.5%"}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"availability":0.75`) {
		t.Fatalf("%s", b)
	}
	r.Availability = math.NaN()
	b, _ = json.Marshal(r)
	if !strings.Contains(string(b), `"availability":null`) {
		t.Fatalf("%s", b)
	}
}

func TestSLATiersOrdered(t *testing.T) {
	for i := 1; i < len(SLATiers); i++ {
		if SLATiers[i].Min >= SLATiers[i-1].Min {
			t.Fatalf("tiers must go from best to worst: %v", SLATiers)
		}
	}
}

func TestCleanMessage(t *testing.T) {
	for in, want := range map[string]string{
		"SSH-2.0-OpenSSH_9.9":                    "SSH-2.0-OpenSSH_9.9",
		"état ✓ 日本":                              "état ✓ 日本",
		"a\tb\r\nc":                              "a b  c",
		"x\x00y\xffz":                            "xy\uFFFDz",
		"\x1b]0;title\x07\x1b[2Jall \u009b31mok": "]0;title[2Jall 31mok",
		"\u202eevil":                             "evil",
		strings.Repeat("é", 500):                 strings.Repeat("é", 500),
		strings.Repeat("é", 501):                 strings.Repeat("é", 500) + "…",
	} {
		got := CleanMessage(in)
		if got != want {
			t.Errorf("CleanMessage(%.40q) = %.40q, want %.40q", in, got, want)
		}
		if again := CleanMessage(got); again != got {
			t.Errorf("a second clean changes %.40q to %.40q", got, again)
		}
	}
}
