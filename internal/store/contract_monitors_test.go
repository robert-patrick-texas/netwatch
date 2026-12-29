package store_test

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/rollup"
	"netwatch/internal/store"
)

func count(t *testing.T, st fullStore, q string, args ...any) int {
	t.Helper()
	n, err := st.Count(ctx, q, args...)
	must(t, err)
	return n
}

// rowsOf counts the rows that name a monitor in each table that can.
func rowsOf(t *testing.T, st fullStore, id domain.MonitorID) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"observations", "latency_buckets", "alert_state", "incidents", "monitor_exclusions"} {
		if n := count(t, st, `SELECT count(*) FROM `+table+` WHERE monitor_id=?`, id); n > 0 {
			out[table] = n
		}
	}
	return out
}

func caseUpdateMonitor(t *testing.T, st fullStore) {
	clk := clock.NewFake(base.Add(time.Hour))
	st.SetClock(clk)
	must(t, st.UpsertEndpoint(ctx, domain.Endpoint{ID: "e1", HostID: "h1", Name: "ep", Target: "192.0.2.1", IPFamily: domain.IPAny, CreatedAt: base, UpdatedAt: base}))
	must(t, st.UpsertEndpoint(ctx, domain.Endpoint{ID: "e2", HostID: "h1", Name: "other", Target: "192.0.2.2", IPFamily: domain.IPAny, CreatedAt: base, UpdatedAt: base}))
	seedMonitor(t, st, "m1")
	until := base.Add(2 * time.Hour)
	must(t, st.SetPaused(ctx, "m1", true))
	must(t, st.SetMaintenance(ctx, "m1", &until))

	// The caller read the monitor before the pause: the edit must not undo it.
	edit := domain.Monitor{
		ID: "m1", EndpointID: "e2", PrimaryGroup: "g2", DisplayGroups: []domain.GroupID{"g3"}, Name: "new name", Type: domain.CheckHTTP,
		Params: map[string]string{"port": "8443"}, IntervalNs: int64(30 * time.Second), TimeoutNs: int64(2 * time.Second),
		SpreadN: 5, FailThreshold: 4, RecoverThreshold: 3, Tags: []string{"a", "b"},
	}
	clk.Advance(time.Minute)
	must(t, st.UpdateMonitor(ctx, edit, domain.Endpoint{Target: "2001:db8::1", IPFamily: domain.IPv6}))
	got, err := st.GetMonitor(ctx, "m1")
	must(t, err)
	want := edit
	want.EndpointID, want.Type = "e1", domain.CheckICMP
	want.Paused, want.MaintenanceUntil = true, &until
	want.CreatedAt, want.UpdatedAt = base, clk.Now()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("monitor = %+v\nwant      %+v", got, want)
	}
	ep, err := st.GetEndpoint(ctx, "e1")
	must(t, err)
	if ep.Target != "2001:db8::1" || ep.IPFamily != domain.IPv6 || ep.HostID != "h1" || ep.Name != "ep" {
		t.Errorf("endpoint = %+v", ep)
	}
	if other, _ := st.GetEndpoint(ctx, "e2"); other.Target != "192.0.2.2" {
		t.Errorf("another endpoint changed: %+v", other)
	}
	edit.ID = "nope"
	if err := st.UpdateMonitor(ctx, edit, ep); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown monitor: %v, want ErrNotFound", err)
	}
	// Without its endpoint the edit fails as a whole.
	must(t, st.Exec(ctx, `DELETE FROM endpoints WHERE id='e1'`))
	edit.ID, edit.Name = "m1", "half done"
	if err := st.UpdateMonitor(ctx, edit, ep); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing endpoint: %v, want ErrNotFound", err)
	}
	if got, _ := st.GetMonitor(ctx, "m1"); got.Name != "new name" {
		t.Errorf("a failed edit left the name %q", got.Name)
	}
}

func caseDeleteMonitor(t *testing.T, st fullStore) {
	st.SetClock(clock.NewFake(base.Add(time.Hour)))
	for _, h := range []domain.HostID{"h1", "h2"} {
		must(t, st.UpsertHost(ctx, domain.Host{ID: h, Name: string(h)}))
	}
	// m1 and m2 share an endpoint. m3 has another one on the same host.
	for ep, h := range map[domain.EndpointID]domain.HostID{"e1": "h1", "e3": "h1", "e4": "h2"} {
		must(t, st.UpsertEndpoint(ctx, domain.Endpoint{ID: ep, HostID: h, Target: "192.0.2.1"}))
	}
	outbox := func(id, incident string) {
		must(t, st.EnqueueOutbox(ctx, domain.NotifyOutboxItem{ID: id, ChannelID: "c1", IncidentID: incident, NextAttempt: base, CreatedAt: base}))
	}
	for id, ep := range map[domain.MonitorID]domain.EndpointID{"m1": "e1", "m2": "e1", "m3": "e3", "m4": "e4"} {
		must(t, st.UpsertMonitor(ctx, domain.Monitor{ID: id, EndpointID: ep, PrimaryGroup: "g1", Name: string(id), Type: domain.CheckICMP}))
		o := obsAt("o-"+string(id), id, base)
		s, e := rollup.Align1m(base)
		_, err := st.ApplyObservationRollup(ctx, o, rollup.FromObservation(id, s, e, o))
		must(t, err)
		must(t, st.PutAlertState(ctx, domain.AlertState{MonitorID: id, State: domain.StateDown}))
		must(t, st.OpenIncident(ctx, domain.Incident{ID: "i-" + string(id), MonitorID: id, OpenedAt: base, State: domain.StateDown}))
		must(t, st.SetPaused(ctx, id, true))
		for _, kind := range []string{"due", "dead", "sent"} {
			outbox(kind+"-"+string(id), "i-"+string(id))
		}
		must(t, st.MarkOutboxDeadLetter(ctx, "dead-"+string(id), base, "gave up"))
		must(t, st.MarkOutboxDelivered(ctx, "sent-"+string(id), base))
	}
	must(t, st.UpsertStatusPage(ctx, domain.StatusPage{ID: "p1", Slug: "both", Title: "t", MonitorIDs: []domain.MonitorID{"m2", "m1", "m3"}}))
	must(t, st.UpsertStatusPage(ctx, domain.StatusPage{ID: "p2", Slug: "one", Title: "t", MonitorIDs: []domain.MonitorID{"m1"}}))

	if err := st.DeleteMonitor(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown monitor: %v, want ErrNotFound", err)
	}
	must(t, st.DeleteMonitor(ctx, "m1"))
	if got := rowsOf(t, st, "m1"); len(got) != 0 {
		t.Errorf("rows left of m1: %v", got)
	}
	if n := count(t, st, `SELECT count(*) FROM monitors WHERE id='m1'`); n != 0 {
		t.Error("the monitor is still there")
	}
	if n := count(t, st, `SELECT count(*) FROM notify_outbox WHERE incident_id='i-m1' AND id<>'sent-m1'`); n != 0 {
		t.Errorf("%d undelivered notifications left of m1", n)
	}
	if n := count(t, st, `SELECT count(*) FROM notify_outbox`); n != 10 {
		t.Errorf("outbox holds %d items, want 10: 9 of the others and the one delivered", n)
	}
	for slug, want := range map[string][]domain.MonitorID{"both": {"m2", "m3"}, "one": {}} {
		sp, err := st.GetStatusPageBySlug(ctx, slug)
		must(t, err)
		if !reflect.DeepEqual(sp.MonitorIDs, want) {
			t.Errorf("page %s shows %v, want %v", slug, sp.MonitorIDs, want)
		}
	}
	whole := map[string]int{"observations": 1, "latency_buckets": 1, "alert_state": 1, "incidents": 1, "monitor_exclusions": 1}
	for _, id := range []domain.MonitorID{"m2", "m3", "m4"} {
		if got := rowsOf(t, st, id); !reflect.DeepEqual(got, whole) {
			t.Errorf("rows of %s = %v, want them untouched", id, got)
		}
	}
	// The endpoint and the host go with the last monitor that uses them.
	left := func(wantEndpoints, wantHosts int) {
		t.Helper()
		if e, h := count(t, st, `SELECT count(*) FROM endpoints`), count(t, st, `SELECT count(*) FROM hosts`); e != wantEndpoints || h != wantHosts {
			t.Errorf("%d endpoints and %d hosts left, want %d and %d", e, h, wantEndpoints, wantHosts)
		}
	}
	left(3, 2)
	must(t, st.DeleteMonitor(ctx, "m2"))
	left(2, 2)
	must(t, st.DeleteMonitor(ctx, "m3"))
	left(1, 1)
}

// A write for a monitor that is being deleted must leave no rows. Each kind of
// write runs on its own, so none of them hides behind the lock of another.
func caseDeleteDuringChecks(t *testing.T, st fullStore) {
	s, e := rollup.Align1m(base)
	writes := map[string]func(mon domain.MonitorID, id string) error{
		"ApplyObservation": func(mon domain.MonitorID, id string) error {
			return st.ApplyObservation(ctx, obsAt(id, mon, base))
		},
		"ApplyObservationRollup": func(mon domain.MonitorID, id string) error {
			o := obsAt(id, mon, base)
			_, err := st.ApplyObservationRollup(ctx, o, rollup.FromObservation(mon, s, e, o))
			return err
		},
		"PutAlertState": func(mon domain.MonitorID, _ string) error {
			return st.PutAlertState(ctx, domain.AlertState{MonitorID: mon, State: domain.StateDown})
		},
		"OpenIncident": func(mon domain.MonitorID, id string) error {
			return st.OpenIncident(ctx, domain.Incident{ID: id, MonitorID: mon, OpenedAt: base})
		},
	}
	for name, write := range writes {
		for round := range 3 {
			mon := domain.MonitorID(fmt.Sprintf("%s-%d", name, round))
			seedMonitor(t, st, mon)
			const writers = 4
			stored := make(chan struct{}, writers)
			var wg sync.WaitGroup
			for w := range writers {
				wg.Go(func() {
					for i := 0; ; i++ {
						err := write(mon, fmt.Sprintf("%s-%d-%d", mon, w, i))
						if i == 0 {
							stored <- struct{}{}
						}
						if err != nil {
							if !errors.Is(err, store.ErrNoMonitor) {
								t.Errorf("%s: %v, want ErrNoMonitor", mon, err)
							}
							return
						}
					}
				})
			}
			for range writers {
				<-stored
			}
			err := st.DeleteMonitor(ctx, mon)
			if err != nil {
				t.Errorf("delete %s: %v", mon, err)
				must(t, st.Exec(ctx, `DELETE FROM monitors WHERE id=?`, mon)) // ends the writers
			}
			wg.Wait()
			if got := rowsOf(t, st, mon); len(got) != 0 {
				t.Errorf("%s: rows left after the delete: %v", mon, got)
			}
		}
	}
}

// A status page that is stored while a monitor on it is deleted keeps the edit.
func casePageEditDuringDelete(t *testing.T, st fullStore) {
	for round := range 60 {
		gone := domain.MonitorID(fmt.Sprintf("m%d", round))
		seedMonitor(t, st, gone)
		page := domain.StatusPage{ID: "p1", Slug: "s", Title: "t", MonitorIDs: []domain.MonitorID{gone, "keep"}}
		must(t, st.UpsertStatusPage(ctx, page))
		page.MonitorIDs = []domain.MonitorID{"keep", "new"}
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := st.DeleteMonitor(ctx, gone); err != nil {
				t.Error(err)
			}
		})
		for range 1 + round%10 { // the last edit lands at a different moment of the delete
			if err := st.UpsertStatusPage(ctx, page); err != nil {
				t.Error(err)
			}
		}
		wg.Wait()
		got, err := st.GetStatusPageBySlug(ctx, "s")
		must(t, err)
		if !reflect.DeepEqual(got.MonitorIDs, page.MonitorIDs) {
			t.Fatalf("round %d: the page shows %v, want the edit %v", round, got.MonitorIDs, page.MonitorIDs)
		}
	}
}

func caseDeleteGroup(t *testing.T, st fullStore) {
	for id, parent := range map[domain.GroupID]domain.GroupID{"root": "", "a": "root", "a1": "a", "shown": "root"} {
		g := domain.Group{ID: id, Name: string(id)}
		if parent != "" {
			g.ParentID = &parent
		}
		must(t, st.UpsertGroup(ctx, g))
	}
	must(t, st.UpsertMonitor(ctx, domain.Monitor{ID: "m1", EndpointID: "e1", PrimaryGroup: "a1", DisplayGroups: []domain.GroupID{"shown"}}))
	for id, why := range map[domain.GroupID]string{"a": "holds a group", "a1": "holds a monitor", "shown": "shows a monitor"} {
		if err := st.DeleteGroup(ctx, id); !errors.Is(err, store.ErrGroupInUse) {
			t.Errorf("group %s %s: %v, want ErrGroupInUse", id, why, err)
		}
	}
	if err := st.DeleteGroup(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown group: %v, want ErrNotFound", err)
	}
	must(t, st.DeleteMonitor(ctx, "m1"))
	for _, id := range []domain.GroupID{"a1", "a", "shown"} {
		must(t, st.DeleteGroup(ctx, id))
	}
	groups, err := st.ListGroups(ctx)
	must(t, err)
	if len(groups) != 1 || groups[0].ID != "root" {
		t.Errorf("groups left = %+v, want the root", groups)
	}
}

func caseNoMonitor(t *testing.T, st fullStore) {
	o := obsAt("o1", "gone", base)
	s, e := rollup.Align1m(base)
	isNew, err := st.ApplyObservationRollup(ctx, o, rollup.FromObservation("gone", s, e, o))
	if isNew || !errors.Is(err, store.ErrNoMonitor) {
		t.Errorf("ApplyObservationRollup = %v, %v; want ErrNoMonitor", isNew, err)
	}
	for name, err := range map[string]error{
		"ApplyObservation": st.ApplyObservation(ctx, o),
		"PutAlertState":    st.PutAlertState(ctx, domain.AlertState{MonitorID: "gone", State: domain.StateDown}),
		"OpenIncident":     st.OpenIncident(ctx, domain.Incident{ID: "i1", MonitorID: "gone", OpenedAt: base}),
	} {
		if !errors.Is(err, store.ErrNoMonitor) {
			t.Errorf("%s: %v, want ErrNoMonitor", name, err)
		}
	}
	if got := rowsOf(t, st, "gone"); len(got) != 0 {
		t.Errorf("rows without a monitor: %v", got)
	}
}

// exclusions lists a monitor's history as "kind start end", in minutes after base.
func exclusions(t *testing.T, st fullStore, id domain.MonitorID) []string {
	t.Helper()
	list, err := st.ListExclusions(ctx, id, base.Add(-1000*time.Hour), base.Add(1000*time.Hour))
	must(t, err)
	out := []string{}
	for _, x := range list {
		if x.MonitorID != id || x.Start.Location() != time.UTC {
			t.Errorf("exclusion = %+v", x)
		}
		end := "open"
		if x.End != nil {
			end = fmt.Sprint(x.End.Sub(base).Minutes())
		}
		out = append(out, fmt.Sprintf("%s %v %s", x.Kind, x.Start.Sub(base).Minutes(), end))
	}
	return out
}

func wantExclusions(t *testing.T, st fullStore, id domain.MonitorID, want ...string) {
	t.Helper()
	if got := exclusions(t, st, id); !reflect.DeepEqual(got, append([]string{}, want...)) {
		t.Errorf("exclusions of %s = %q, want %q", id, got, want)
	}
}

func casePauseHistory(t *testing.T, st fullStore) {
	clk := clock.NewFake(base)
	st.SetClock(clk)
	seedMonitor(t, st, "m1")
	seedMonitor(t, st, "m2")
	must(t, st.SetPaused(ctx, "m1", false)) // not paused: nothing to end
	wantExclusions(t, st, "m1")
	must(t, st.SetPaused(ctx, "m1", true))
	clk.Advance(time.Minute)
	must(t, st.SetPaused(ctx, "m1", true)) // a second pause keeps the first start
	wantExclusions(t, st, "m1", "pause 0 open")
	clk.Advance(time.Minute)
	must(t, st.SetPaused(ctx, "m1", false))
	clk.Advance(time.Minute)
	must(t, st.SetPaused(ctx, "m1", false)) // a second resume keeps the first end
	wantExclusions(t, st, "m1", "pause 0 2")
	// A pause that ends at once covers no time. The next one may start at the same instant.
	must(t, st.SetPaused(ctx, "m1", true))
	must(t, st.SetPaused(ctx, "m1", false))
	wantExclusions(t, st, "m1", "pause 0 2")
	must(t, st.SetPaused(ctx, "m1", true))
	wantExclusions(t, st, "m1", "pause 0 2", "pause 3 open")
	wantExclusions(t, st, "m2")
	if n := count(t, st, `SELECT count(*) FROM monitor_exclusions`); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}

func caseMaintenanceHistory(t *testing.T, st fullStore) {
	clk := clock.NewFake(base)
	st.SetClock(clk)
	seedMonitor(t, st, "m1")
	at := func(min int) *time.Time { return ptr(base.Add(time.Duration(min) * time.Minute)) }
	must(t, st.SetMaintenance(ctx, "m1", nil)) // none is active
	must(t, st.SetMaintenance(ctx, "m1", at(-5)))
	wantExclusions(t, st, "m1")
	must(t, st.SetMaintenance(ctx, "m1", at(30))) // written with its planned end
	wantExclusions(t, st, "m1", "maintenance 0 30")
	clk.Set(*at(10))
	must(t, st.SetMaintenance(ctx, "m1", at(20))) // still active: the end moves
	wantExclusions(t, st, "m1", "maintenance 0 20")
	clk.Set(*at(15))
	must(t, st.SetMaintenance(ctx, "m1", nil)) // cleared early
	wantExclusions(t, st, "m1", "maintenance 0 15")
	clk.Set(*at(40))
	must(t, st.SetMaintenance(ctx, "m1", at(50)))
	clk.Set(*at(50)) // expired: a clear, and a new window, leave it as it was
	must(t, st.SetMaintenance(ctx, "m1", nil))
	must(t, st.SetMaintenance(ctx, "m1", at(70)))
	wantExclusions(t, st, "m1", "maintenance 0 15", "maintenance 40 50", "maintenance 50 70")
	clk.Set(*at(65))
	must(t, st.SetMaintenance(ctx, "m1", at(62))) // an end in the past ends it now
	// A pause during a maintenance is a row of its own.
	must(t, st.SetPaused(ctx, "m1", true))
	clk.Set(*at(80))
	must(t, st.SetMaintenance(ctx, "m1", at(90)))
	wantExclusions(t, st, "m1", "maintenance 0 15", "maintenance 40 50", "maintenance 50 65", "pause 65 open", "maintenance 80 90")
}

func caseListExclusions(t *testing.T, st fullStore) {
	clk := clock.NewFake(base)
	st.SetClock(clk)
	seedMonitor(t, st, "m1")
	must(t, st.SetMaintenance(ctx, "m1", ptr(base.Add(10*time.Minute)))) // [0,10)
	clk.Advance(20 * time.Minute)
	must(t, st.SetPaused(ctx, "m1", true)) // [20, open)
	for _, c := range []struct{ from, to, want int }{
		{-10, 0, 0}, {-10, 1, 1}, {9, 20, 1}, {10, 20, 0}, {9, 21, 2}, {500, 501, 1},
	} {
		got, err := st.ListExclusions(ctx, "m1", base.Add(time.Duration(c.from)*time.Minute), base.Add(time.Duration(c.to)*time.Minute))
		must(t, err)
		if len(got) != c.want {
			t.Errorf("[%d, %d) = %+v, want %d", c.from, c.to, got, c.want)
		}
	}
}

func caseObservationsBetween(t *testing.T, st fullStore) {
	seedMonitor(t, st, "m1")
	seedMonitor(t, st, "m2")
	for id, at := range map[string]time.Duration{"before": -time.Microsecond, "at-from": 0, "a": time.Second, "B": time.Second,
		"half": 1500 * time.Millisecond, "at-to": 2 * time.Second} {
		must(t, st.ApplyObservation(ctx, obsAt(id, "m1", base.Add(at))))
	}
	must(t, st.ApplyObservation(ctx, obsAt("other", "m2", base.Add(time.Second))))
	list, err := st.ListObservationsBetween(ctx, "m1", base.In(zone), base.Add(2*time.Second))
	must(t, err)
	if got := obsIDs(list); !reflect.DeepEqual(got, []string{"at-from", "B", "a", "half"}) {
		t.Errorf("observations = %v, want [at-from B a half]", got)
	}
	list, err = st.ListObservationsBefore(ctx, "m1", base.Add(1500*time.Millisecond).In(zone), 3)
	must(t, err)
	if got := obsIDs(list); !reflect.DeepEqual(got, []string{"a", "B", "at-from"}) {
		t.Errorf("observations before = %v, want [a B at-from]", got)
	}
}
