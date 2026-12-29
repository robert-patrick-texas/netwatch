package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"netwatch/internal/app"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
	"netwatch/internal/store"
)

// noticeRig is a service with a fake clock and one webhook channel.
type noticeRig struct {
	t    *testing.T
	svc  *app.Service
	st   *store.SQLite
	clk  *clock.Fake
	hits func() int
	m    domain.Monitor
}

func newNoticeRig(t *testing.T) *noticeRig {
	t.Helper()
	svc, st := setupSvc(t)
	clk := clock.NewFake(t0)
	svc.Clock, st.Clock = clk, clk
	hs, hits, _ := hookServer(t, 204)
	r := &noticeRig{t: t, svc: svc, st: st, clk: clk, hits: func() int { return int(hits.Load()) }, m: monitor(t, svc, "web")}
	_, err := svc.UpsertNotifyChannel(context.Background(), domain.NotifyChannel{ID: "hook", Name: "hook", Type: "webhook", Enabled: true, Params: map[string]string{"url": hs.URL}})
	r.must(err)
	return r
}

func (r *noticeRig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// change reports a result at the time of the clock.
func (r *noticeRig) change(prev, next domain.CheckState) {
	r.t.Helper()
	r.must(r.svc.HandleStateChange(context.Background(), r.st, r.m, domain.StateChange{Prev: prev, Next: next, Message: "x", At: r.clk.Now()}))
}

// events returns the notices ever queued, as "event time".
func (r *noticeRig) events() []string {
	r.t.Helper()
	var out []string
	for _, it := range due(r.t, r.st, r.clk.Now().Add(time.Hour)) {
		var p notify.Payload
		r.must(json.Unmarshal([]byte(it.Payload), &p))
		out = append(out, p.Event+" "+p.At.Format(time.TimeOnly))
	}
	slices.Sort(out)
	return out
}

func (r *noticeRig) want(want ...string) {
	r.t.Helper()
	if got := r.events(); !slices.Equal(got, want) {
		r.t.Fatalf("notices = %q, want %q", got, want)
	}
}

// TestSilentTimesDelayTheIncident takes a monitor down in a pause and keeps it
// down through a maintenance window. It is still down after that: only then
// somebody must hear of it.
func TestSilentTimesDelayTheIncident(t *testing.T) {
	const up, down, degraded = domain.StateHealthy, domain.StateDown, domain.StateDegraded
	ctx := context.Background()
	r := newNoticeRig(t)
	r.must(r.st.SetPaused(ctx, r.m.ID, true))
	r.clk.Advance(time.Minute) // the end of a check that ran when the pause began
	r.change(up, down)
	r.must(r.st.SetPaused(ctx, r.m.ID, false))
	until := t0.Add(time.Hour)
	r.must(r.st.SetMaintenance(ctx, r.m.ID, &until))
	r.clk.Advance(time.Minute)
	r.change(down, down)
	r.want()
	if incs, err := r.svc.ListIncidents(ctx, r.m.ID, 10); err != nil || len(incs) != 0 {
		t.Fatalf("incidents in the silent time: %+v %v", incs, err)
	}

	r.clk.Set(until.Add(time.Second))
	r.change(down, down)
	r.want("open 13:00:01")
	r.clk.Advance(time.Minute)
	r.change(down, down)
	r.change(down, degraded)
	r.want("open 13:00:01") // one incident, one notice

	r.must(r.st.SetPaused(ctx, r.m.ID, true)) // a recovery counts, also in a pause
	r.change(degraded, up)
	r.want("open 13:00:01", "resolve 13:01:01")
	incs, err := r.svc.ListIncidents(ctx, r.m.ID, 10)
	if err != nil || len(incs) != 1 || incs[0].ResolvedAt == nil || !incs[0].ResolvedAt.Equal(r.clk.Now()) {
		t.Fatalf("incidents: %+v %v", incs, err)
	}
	r.change(down, up) // no open incident
	r.want("open 13:00:01", "resolve 13:01:01")
}

// TestNobodyHearsOfTheEndAlone opens an incident while no channel is enabled.
func TestNobodyHearsOfTheEndAlone(t *testing.T) {
	ctx := context.Background()
	r := newNoticeRig(t)
	ch, err := r.st.GetNotifyChannel(ctx, "hook")
	r.must(err)
	ch.Enabled = false
	r.must(r.st.UpsertNotifyChannel(ctx, ch))
	r.change(domain.StateHealthy, domain.StateDown)
	ch.Enabled = true
	r.must(r.st.UpsertNotifyChannel(ctx, ch))
	r.change(domain.StateDown, domain.StateHealthy)
	r.want()
}

// readOnlyOutbox can be read and not written, as a database on a full disk.
type readOnlyOutbox struct{ store.Store }

func (readOnlyOutbox) MarkOutboxRetry(context.Context, string, int, time.Time, string) error {
	return errors.New("disk full")
}

func (readOnlyOutbox) MarkOutboxDelivered(context.Context, string, time.Time) error {
	return errors.New("disk full")
}

func TestNoticeIsNotSentAgainAndAgainWhileTheDatabaseTakesNoWrites(t *testing.T) {
	ctx := context.Background()
	r := newNoticeRig(t)
	r.change(domain.StateHealthy, domain.StateDown)
	r.svc.Store = readOnlyOutbox{r.st}
	for range 3 {
		if err := r.svc.DrainOutbox(ctx, reg()); err == nil {
			t.Fatal("want an error from a database that takes no writes")
		}
		r.clk.Advance(time.Minute)
	}
	if r.hits() != 0 {
		t.Fatalf("sent %d times, and none of them is on record", r.hits())
	}
	r.svc.Store = r.st
	for range 2 {
		r.must(r.svc.DrainOutbox(ctx, reg()))
	}
	if r.hits() != 1 {
		t.Fatalf("sent %d times, want once", r.hits())
	}
}

func TestUncleanStopIsReportedOnceAnHour(t *testing.T) {
	ctx := context.Background()
	r := newNoticeRig(t)
	for range 3 { // a daemon that fails at each start
		r.must(r.svc.ReportUncleanStop(ctx, t0.Add(-time.Minute), 17))
		r.clk.Advance(2 * time.Second)
	}
	r.want("restart 12:00:00")
	item := due(t, r.st, r.clk.Now())[0]
	for _, part := range []string{"2026-12-01T11:59:00Z", "17 bytes"} {
		if !strings.Contains(item.Payload, part) {
			t.Fatalf("payload lacks %q: %s", part, item.Payload)
		}
	}
	r.clk.Advance(time.Hour)
	r.must(r.svc.ReportUncleanStop(ctx, t0, 0))
	r.want("restart 12:00:00", "restart 13:00:06")
}
