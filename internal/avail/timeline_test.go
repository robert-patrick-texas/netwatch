package avail

import (
	"math"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
)

// clockTime reads "10:04", "10:04:30" or "10:04:30.000000001" on the tests' day.
func clockTime(t *testing.T, s string) time.Time {
	t.Helper()
	if strings.Count(s, ":") == 1 {
		s += ":00"
	}
	tm, err := time.Parse("2006-01-02 15:04:05", "2026-01-01 "+s)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

// checks reads "10:00+ 10:01- 10:02~": the time a check finished, then ok,
// fail or degraded.
func checks(t *testing.T, list string) []domain.Observation {
	t.Helper()
	outcomes := map[byte]domain.Outcome{'+': domain.OutcomeOK, '-': domain.OutcomeFail, '~': domain.OutcomeDegraded}
	var out []domain.Observation
	for _, f := range strings.Fields(list) {
		n := len(f) - 1
		out = append(out, domain.Observation{MonitorID: "m1", FinishedAt: clockTime(t, f[:n]), Outcome: outcomes[f[n]]})
	}
	return out
}

// exclusions reads "10:05-10:08 10:06-": a start and an end, or a start alone
// while the exclusion lasts.
func exclusions(t *testing.T, list string) []domain.Exclusion {
	t.Helper()
	var out []domain.Exclusion
	for _, f := range strings.Fields(list) {
		start, end, _ := strings.Cut(f, "-")
		e := domain.Exclusion{MonitorID: "m1", Start: clockTime(t, start)}
		if end != "" {
			at := clockTime(t, end)
			e.End = &at
		}
		out = append(out, e)
	}
	return out
}

func TestTimelines(t *testing.T) {
	const s, m = time.Second, time.Minute
	for _, c := range []struct {
		name             string
		from, to, now    string // now is to when it is empty
		checks           string
		excl             string
		fail, recover    int           // 3 and 2 when they are 0
		stale            time.Duration // 2m when it is 0
		up, down         time.Duration
		excluded, unseen time.Duration
	}{
		{
			// The worked example of docs/MEASUREMENT.md.
			name: "worked example", from: "10:00", to: "10:15", now: "10:14",
			checks: "9:58+ 9:59- 10:00- 10:01- 10:02+ 10:03+ 10:04+ 10:05+ 10:06+ 10:10+ 10:11+",
			excl:   "10:05-10:08 10:06:30-10:09:30",
			up:     6 * m, down: 2 * m, excluded: 4*m + 30*s, unseen: 2*m + 30*s,
		},
		{
			name: "maintenance, then a pause", from: "10:00", to: "10:10",
			checks: "10:00+ 10:01+ 10:02- 10:03- 10:04- 10:05+ 10:06+ 10:07+ 10:09:30+",
			excl:   "10:06-10:08 10:08-10:09:30",
			up:     4*m + 30*s, down: 2 * m, excluded: 3*m + 30*s,
		},

		// The start of the window.
		{name: "no check", from: "10:00", to: "10:10", unseen: 10 * m},
		{name: "up before the window", from: "10:00", to: "10:02", checks: "9:59:30+ 10:00:30+ 10:01:30+", up: 2 * m},
		{name: "down before the window", from: "10:00", to: "10:03", checks: "9:57:30- 9:58:30- 9:59:30- 10:00:30+ 10:01:30+ 10:02:30+",
			up: 90 * s, down: 90 * s},
		{name: "the fail counter starts before the window", from: "10:00", to: "10:02",
			checks: "9:57:30+ 9:58:30- 9:59:30- 10:00:30- 10:01:30-", up: 30 * s, down: 90 * s},
		{name: "the recover counter starts before the window", from: "10:00", to: "10:02",
			checks: "9:56:30- 9:57:30- 9:58:30- 9:59:30+ 10:00:30+ 10:01:30+", up: 90 * s, down: 30 * s},
		{name: "the last check before the window is stale", from: "10:00", to: "10:04", checks: "9:50- 9:51- 9:52- 10:01+ 10:02+ 10:03+",
			up: 2 * m, down: m, unseen: m},
		{name: "stale inside the window", from: "10:00", to: "10:04", checks: "9:59+", up: m, unseen: 3 * m},
		{name: "a new monitor fails, below the threshold", from: "10:00", to: "10:04", checks: "10:00- 10:01- 10:02- 10:03-",
			down: 2 * m, unseen: 2 * m},

		// Gaps and exact edges.
		{name: "a gap of exactly the stale limit", from: "10:00", to: "10:03", checks: "10:00+ 10:02+", up: 3 * m},
		{name: "a gap one nanosecond longer", from: "10:00", to: "10:03", checks: "10:00+ 10:02:00.000000001+", up: 3*m - 1, unseen: 1},
		{name: "a check one nanosecond after the start", from: "10:00", to: "10:01", checks: "10:00:00.000000001+", up: m - 1, unseen: 1},
		{name: "two checks at the same moment", from: "10:00", to: "10:02", checks: "10:00+ 10:01- 10:01+", up: 2 * m},
		{name: "a check at the end of the window", from: "10:00", to: "10:01", checks: "10:00+ 10:01-", fail: 1, up: m},
		{name: "degraded is up, and does not end a downtime", from: "10:00", to: "10:06", checks: "10:00~ 10:01- 10:02- 10:03- 10:04~ 10:05+",
			up: 3 * m, down: 3 * m},

		// The end of the window.
		{name: "after the last check, up to the stale limit", from: "10:00", to: "10:10", checks: "10:00+ 10:01+", up: 3 * m, unseen: 7 * m},
		{name: "the future is unknown", from: "10:00", to: "10:10", now: "10:01:30", checks: "10:00+ 10:01+", up: 90 * s, unseen: 8*m + 30*s},
		{name: "a window in the future", from: "10:05", to: "10:10", now: "10:04", checks: "10:03+ 10:04+", excl: "10:06-10:07", unseen: 5 * m},
		{name: "a check after now, from a clock that stepped back", from: "10:00", to: "10:10", now: "10:02", checks: "10:00+ 10:01+ 10:05-",
			fail: 1, up: 2 * m, unseen: 8 * m},

		// Exclusions.
		{name: "a past pause stays excluded", from: "10:00", to: "10:10", checks: "10:00+ 10:01+ 10:06+ 10:07+ 10:08+ 10:09+", excl: "10:01:30-10:06",
			up: 5*m + 30*s, excluded: 4*m + 30*s},
		{name: "from a resume to the next check is unknown", from: "10:00", to: "10:10", checks: "10:00+ 10:01+ 10:07+ 10:09+", excl: "10:02-10:06:15",
			up: 5 * m, excluded: 4*m + 15*s, unseen: 45 * s},
		{name: "an open pause ends now", from: "10:00", to: "10:10", now: "10:08", checks: "10:00+ 10:01+", excl: "10:02-",
			up: 2 * m, excluded: 6 * m, unseen: 2 * m},
		{name: "a pause does not change the time before it", from: "10:00", to: "10:04", checks: "10:00- 10:01+ 10:02+", fail: 1, excl: "10:03-",
			up: m, down: 2 * m, excluded: m},
		{name: "planned maintenance is excluded up to now", from: "10:00", to: "10:10", now: "10:03", checks: "10:00+ 10:01+ 10:02+", excl: "10:02-10:09",
			up: 2 * m, excluded: m, unseen: 7 * m},
		{name: "an exclusion over the whole window", from: "10:00", to: "10:04", checks: "10:01-", excl: "9:00-11:00", excluded: 4 * m},
		{name: "exclusions that overlap", from: "10:00", to: "10:10", checks: "10:00+ 10:02+ 10:04+ 10:06+ 10:08+", excl: "10:01-10:04 10:03-10:05",
			up: 6 * m, excluded: 4 * m},
		{name: "one inside another", from: "10:00", to: "10:10", checks: "10:00+ 10:02+ 10:04+ 10:06+ 10:08+", excl: "10:01-10:07 10:02-10:03 10:04-10:05",
			up: 4 * m, excluded: 6 * m},
		{name: "an open one over a closed one", from: "10:00", to: "10:10", checks: "10:00+ 10:02+", excl: "10:03- 10:04-10:05", up: 3 * m, excluded: 7 * m},
		{name: "two that touch, and one nanosecond", from: "10:00", to: "10:02", checks: "10:00+", excl: "10:00-10:00:30 10:00:30-10:01 10:01:30-10:01:30.000000001",
			up: m - 1, excluded: m + 1},
		{name: "downtime in maintenance is not down", from: "10:00", to: "10:06", checks: "10:00+ 10:01- 10:02- 10:03- 10:04- 10:05-", excl: "10:03-10:05",
			up: 3 * m, down: m, excluded: 2 * m},

		// The current settings read the whole window.
		{name: "an interval that stays at 5m", from: "10:00", to: "10:15", checks: "10:00+ 10:05+ 10:10+", stale: 10 * m, up: 15 * m},
		{name: "an interval that was 5m is now 1m", from: "10:00", to: "10:15", checks: "10:00+ 10:05+ 10:10+", stale: 2 * m, up: 6 * m, unseen: 9 * m},
		{name: "an interval that was 1m is now 5m", from: "10:00", to: "10:15", checks: "10:00+ 10:01+ 10:02+", stale: 10 * m, up: 12 * m, unseen: 3 * m},
		{name: "a fail threshold of 1", from: "10:00", to: "10:06", checks: "10:00+ 10:01- 10:02- 10:03- 10:04+ 10:05+", fail: 1,
			up: 2 * m, down: 4 * m},
		{name: "a fail threshold of 4", from: "10:00", to: "10:06", checks: "10:00+ 10:01- 10:02- 10:03- 10:04+ 10:05+", fail: 4, up: 6 * m},
	} {
		t.Run(c.name, func(t *testing.T) {
			or := func(v, def int) int {
				if v == 0 {
					return def
				}
				return v
			}
			from, to := clockTime(t, c.from), clockTime(t, c.to)
			now := to
			if c.now != "" {
				now = clockTime(t, c.now)
			}
			rep := FromObservations(from, to, now, checks(t, c.checks), or(c.fail, 3), or(c.recover, 2),
				time.Duration(or(int(c.stale), int(2*m))), exclusions(t, c.excl))
			got := [4]time.Duration{time.Duration(rep.UpNs), time.Duration(rep.DownNs), time.Duration(rep.ExcludedNs), time.Duration(rep.UnknownNs)}
			if want := [4]time.Duration{c.up, c.down, c.excluded, c.unseen}; got != want {
				t.Errorf("up, down, excluded, unknown = %v, want %v", got, want)
			}
			if c.up+c.down+c.excluded+c.unseen != to.Sub(from) {
				t.Errorf("the case adds up to %v, and the window is %v", c.up+c.down+c.excluded+c.unseen, to.Sub(from))
			}
			if want := float64(to.Sub(from)-c.unseen) / float64(to.Sub(from)); rep.Coverage != want {
				t.Errorf("coverage = %v, want %v", rep.Coverage, want)
			}
			if c.up+c.down == 0 {
				if !math.IsNaN(rep.Availability) {
					t.Errorf("availability = %v, want none", rep.Availability)
				}
			} else if want := float64(c.up) / float64(c.up+c.down); rep.Availability != want {
				t.Errorf("availability = %v, want %v", rep.Availability, want)
			}
		})
	}
}

func TestSettlesState(t *testing.T) {
	for list, want := range map[string]bool{
		"":                                   false,
		"10:00+":                             false, // a down monitor needs two
		"10:00+ 10:01+":                      true,
		"10:00+ 10:01- 10:02+ 10:03-":        false,
		"10:00- 10:01-":                      false, // a monitor that is up needs three
		"10:00- 10:01- 10:02-":               true,
		"10:00~ 10:01~ 10:02~ 10:03~":        false, // a down monitor stays down
		"10:00+ 10:01+ 10:02~":               true,
		"10:00- 10:01- 10:02- 10:03+ 10:04~": true,
	} {
		if got := SettlesState(checks(t, list), 3, 2); got != want {
			t.Errorf("SettlesState(%q) = %v, want %v", list, got, want)
		}
	}
}

// thirtyDays is a 30-day window with a check every 10 s, three failed checks
// in each hour, and a pause of 1 minute in each hour.
func thirtyDays() (start, end time.Time, obs []domain.Observation, excl []domain.Exclusion) {
	start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end = start.Add(30 * 24 * time.Hour)
	for at := start; at.Before(end); at = at.Add(10 * time.Second) {
		o := domain.Observation{MonitorID: "m1", FinishedAt: at, Outcome: domain.OutcomeOK}
		if at.Minute() == 10 && at.Second() < 30 {
			o.Outcome = domain.OutcomeFail
		}
		obs = append(obs, o)
		if at.Minute() == 40 && at.Second() == 0 {
			to := at.Add(time.Minute)
			excl = append(excl, domain.Exclusion{MonitorID: "m1", Start: at, End: &to})
		}
	}
	return start, end, obs, excl
}

// 259,200 checks take milliseconds. Looking up the state of each check in a
// list of states, as 0.1.0 did, took over a minute.
func TestThirtyDaysAtTenSeconds(t *testing.T) {
	start, end, obs, excl := thirtyDays()
	rep := FromObservations(start, end, end, obs, 3, 2, 20*time.Second, excl)
	const hours = 30 * 24
	// Down from the third failed check to the second good one.
	down, excluded := int64(hours*20*time.Second), int64(hours*time.Minute)
	if rep.DownNs != down || rep.ExcludedNs != excluded || rep.UnknownNs != 0 || rep.UpNs != int64(hours*time.Hour)-down-excluded {
		t.Errorf("%+v", rep)
	}
}

func BenchmarkThirtyDaysAtTenSeconds(b *testing.B) {
	start, end, obs, excl := thirtyDays()
	b.ReportAllocs()
	for b.Loop() {
		FromObservations(start, end, end, obs, 3, 2, 20*time.Second, excl)
	}
}
