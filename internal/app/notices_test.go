package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	db   *sql.DB
	svc  *app.Service
	st   *store.SQLite
	clk  *clock.Fake
	hits func() int
	m    domain.Monitor
}

func newNoticeRig(t *testing.T) *noticeRig {
	t.Helper()
	dir := t.TempDir()
	svc, st := setupSvcIn(t, dir)
	clk := clock.NewFake(t0)
	svc.Clock, st.Clock = clk, clk
	hs, hits, _ := hookServer(t, 204)
	db, err := sql.Open("sqlite", filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &noticeRig{t: t, db: db, svc: svc, st: st, clk: clk, hits: func() int { return int(hits.Load()) }, m: monitor(t, svc, "web")}
	_, err = svc.UpsertNotifyChannel(context.Background(), domain.NotifyChannel{ID: "hook", Name: "hook", Type: "webhook", Enabled: true, Params: map[string]string{"url": hs.URL}})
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

// events returns the notices ever queued, oldest first, as "event state time".
func (r *noticeRig) events() []string {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT payload FROM notify_outbox ORDER BY created_at, id`)
	r.must(err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var text string
		r.must(rows.Scan(&text))
		var p notify.Payload
		r.must(json.Unmarshal([]byte(text), &p))
		out = append(out, p.Event+" "+string(p.State)+" "+p.At.Format(time.TimeOnly))
	}
	r.must(rows.Err())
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
	r.want("open down 13:00:01")
	r.clk.Advance(time.Minute)
	r.change(down, down)
	r.change(down, degraded)
	r.want("open down 13:00:01") // one incident, one notice

	r.must(r.st.SetPaused(ctx, r.m.ID, true)) // a recovery counts, also in a pause
	r.change(degraded, up)
	r.want("open down 13:00:01", "resolve down 13:01:01")
	incs, err := r.svc.ListIncidents(ctx, r.m.ID, 10)
	if err != nil || len(incs) != 1 || incs[0].ResolvedAt == nil || !incs[0].ResolvedAt.Equal(r.clk.Now()) {
		t.Fatalf("incidents: %+v %v", incs, err)
	}
	r.change(down, up) // no open incident
	r.want("open down 13:00:01", "resolve down 13:01:01")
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

// TestWorseStateGivesOneMoreNotice has a monitor that is degraded for long, as
// by a certificate that expires soon. People must hear when it goes down.
func TestWorseStateGivesOneMoreNotice(t *testing.T) {
	const up, down, degraded = domain.StateHealthy, domain.StateDown, domain.StateDegraded
	r := newNoticeRig(t)
	r.change(up, degraded)
	r.clk.Advance(time.Hour)
	r.change(degraded, degraded)
	r.want("open degraded 12:00:00")

	until := r.clk.Now().Add(time.Minute)
	r.must(r.st.SetMaintenance(t.Context(), r.m.ID, &until))
	r.change(degraded, down) // silent
	r.want("open degraded 12:00:00")
	r.clk.Set(until.Add(time.Second))
	r.change(down, down)
	r.want("open degraded 12:00:00", "open down 13:01:01")

	r.clk.Advance(time.Minute)
	r.change(down, degraded) // not worse
	r.change(degraded, down) // not news
	r.want("open degraded 12:00:00", "open down 13:01:01")
	incs, err := r.svc.ListIncidents(t.Context(), r.m.ID, 10)
	if err != nil || len(incs) != 1 || incs[0].State != down || !incs[0].OpenedAt.Equal(t0) {
		t.Fatalf("incidents: %+v %v, want one, down, since it was degraded", incs, err)
	}
	r.change(down, up)
	r.want("open degraded 12:00:00", "open down 13:01:01", "resolve down 13:02:01")
}

// TestEndOfAnIncidentComesAfterItsStart has a channel that is out of order when
// the incident opens, as when the network of the collector fails.
func TestEndOfAnIncidentComesAfterItsStart(t *testing.T) {
	r := newNoticeRig(t)
	var mu sync.Mutex
	var heard []string
	broken := true
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var p notify.Payload
		_ = json.NewDecoder(req.Body).Decode(&p)
		mu.Lock()
		defer mu.Unlock()
		if broken {
			w.WriteHeader(500)
			return
		}
		heard = append(heard, p.Event)
	}))
	defer hook.Close()
	_, err := r.svc.UpsertNotifyChannel(t.Context(), domain.NotifyChannel{ID: "hook", Name: "hook", Type: "webhook", Enabled: true, Params: map[string]string{"url": hook.URL}})
	r.must(err)
	drain := func() {
		t.Helper()
		r.must(r.svc.DrainOutbox(t.Context(), reg()))
		r.clk.Advance(time.Minute)
	}
	r.change(domain.StateHealthy, domain.StateDown)
	drain()
	drain() // the next try is 2 minutes away
	mu.Lock()
	broken = false
	mu.Unlock()
	r.change(domain.StateDown, domain.StateHealthy)
	for range 4 {
		drain()
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"open", "resolve"}; !slices.Equal(heard, want) {
		t.Fatalf("the channel heard %q, want %q", heard, want)
	}
}

// silentHook accepts a request and never answers. It says when one came.
func silentHook(t *testing.T) (url string, asked <-chan struct{}) {
	t.Helper()
	came, end := make(chan struct{}, 10), make(chan struct{})
	hs := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { came <- struct{}{}; <-end }))
	t.Cleanup(func() { close(end); hs.Close() })
	return hs.URL, came
}

func TestSilentChannelHoldsUpNoOther(t *testing.T) {
	r := newNoticeRig(t) // its channel works
	url, asked := silentHook(t)
	_, err := r.svc.UpsertNotifyChannel(t.Context(), domain.NotifyChannel{Name: "a silent one", Type: "slack", Enabled: true, Params: map[string]string{"url": url}})
	r.must(err)
	for _, name := range []string{"a", "b", "c"} {
		r.m = monitor(t, r.svc, name)
		r.change(domain.StateHealthy, domain.StateDown)
	}
	impatient := &notify.SlackNotifier{WebhookNotifier: &notify.WebhookNotifier{Client: &http.Client{Timeout: 100 * time.Millisecond}}}
	r.must(r.svc.DrainOutbox(t.Context(), notify.NewRegistry(notify.NewWebhook(), impatient)))
	if r.hits() != 3 || len(asked) != 1 {
		t.Fatalf("the channel that works got %d notices, want 3; the silent one %d, want 1 and no more after its timeout", r.hits(), len(asked))
	}
	// The one that was tried waits for its next attempt. The others were not tried.
	if left := due(t, r.st, r.clk.Now()); len(left) != 2 || left[0].Attempts != 0 {
		t.Fatalf("due after that: %+v, want 2 with no attempt", left)
	}
}

func TestStopEndsASend(t *testing.T) {
	r := newNoticeRig(t)
	url, asked := silentHook(t)
	_, err := r.svc.UpsertNotifyChannel(t.Context(), domain.NotifyChannel{ID: "hook", Name: "hook", Type: "webhook", Enabled: true, Params: map[string]string{"url": url}})
	r.must(err)
	r.change(domain.StateHealthy, domain.StateDown)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- r.svc.DrainOutbox(ctx, reg()) }()
	<-asked
	stop()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
	case <-time.After(10 * time.Second): // the notifier waits for 15 seconds
		t.Fatal("the drain goes on after the stop")
	}
	if left := due(t, r.st, r.clk.Now().Add(time.Hour)); len(left) != 1 || left[0].Attempts != 0 {
		t.Fatalf("queue = %+v, want the notice, and no failure of the channel", left)
	}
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
	r.want("restart unknown 12:00:00")
	item := due(t, r.st, r.clk.Now())[0]
	for _, part := range []string{"2026-12-01T11:59:00Z", "17 bytes"} {
		if !strings.Contains(item.Payload, part) {
			t.Fatalf("payload lacks %q: %s", part, item.Payload)
		}
	}
	r.clk.Advance(time.Hour)
	r.must(r.svc.ReportUncleanStop(ctx, t0, 0))
	r.want("restart unknown 12:00:00", "restart unknown 13:00:06")
}
