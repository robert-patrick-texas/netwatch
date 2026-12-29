package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"netwatch/internal/auth"
	"netwatch/internal/buildinfo"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
	"netwatch/internal/store"
)

func (s *Service) Auther() *auth.Auther {
	return &auth.Auther{Store: s.Store, RequireAuth: s.RequireAuth}
}

// CreateToken mints an API token (admin).
func (s *Service) CreateToken(ctx context.Context, name string, role domain.Role) (domain.APIToken, string, error) {
	return s.Auther().CreateToken(ctx, name, role)
}

func (s *Service) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	tokens, err := s.Store.ListTokens(ctx)
	if err != nil {
		return nil, err
	}
	for i := range tokens {
		tokens[i].Hash = ""
	}
	return tokens, nil
}

func (s *Service) RevokeToken(ctx context.Context, id string) error {
	return s.Store.RevokeToken(ctx, id)
}

// HandleStateChange opens or resolves the incident of a monitor, and queues the
// notices. st is the transaction that also stores the result, so neither can be
// lost or doubled. The times are those of the result, which can be old: it may
// have waited in the spool.
//
// It runs at each change of state, and for each result that keeps a monitor down
// or degraded. So a monitor that went down in a pause or a maintenance window,
// and is still down after it, gets its incident then.
func (s *Service) HandleStateChange(ctx context.Context, st store.Store, m domain.Monitor, c domain.StateChange) error {
	inc, err := st.FindOpenIncident(ctx, m.ID)
	open := err == nil
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	switch {
	case c.Next.Bad():
		// Pause and maintenance keep the monitor silent; a recovery still counts below.
		silent, err := st.ListExclusions(ctx, m.ID, c.At, c.At.Add(time.Microsecond))
		if err != nil || len(silent) > 0 {
			return err
		}
		switch {
		case !open:
			inc = domain.Incident{
				ID: string(domain.NewID()), MonitorID: m.ID, OpenedAt: c.At,
				State: c.Next, Message: c.Message, DedupKey: string(m.ID) + ":" + string(c.Next),
			}
			err = st.OpenIncident(ctx, inc)
		case inc.State == domain.StateDegraded && c.Next == domain.StateDown:
			inc.State, inc.Message = c.Next, c.Message
			err = st.SetIncidentState(ctx, inc.ID, inc.State, inc.Message)
		}
		if err != nil {
			return err
		}
	case open && c.Prev.Bad() && c.Next == domain.StateHealthy:
		if err := st.ResolveIncident(ctx, inc.ID, c.At); err != nil {
			return err
		}
	default:
		return nil
	}

	last, err := st.LastNotice(ctx, inc.ID)
	if err != nil {
		return err
	}
	var told notify.Payload // what people know of the incident
	_ = json.Unmarshal([]byte(last), &told)
	p := notify.Payload{
		Event: "open", IncidentID: inc.ID, MonitorID: string(m.ID),
		Monitor: m.Name, State: inc.State, Message: inc.Message, At: inc.OpenedAt,
	}
	key := "open"
	switch {
	case !c.Next.Bad():
		if last == "" {
			return nil // who did not hear of the start does not hear of the end
		}
		p.Event, key, p.At = "resolve", "resolve", c.At
	case c.More:
		return nil // newer results may end the incident: only the last of them tells of it
	case last == "":
	case told.State == domain.StateDegraded && inc.State == domain.StateDown:
		key, p.At = "down", c.At // it got worse: the same incident, and one notice more
	default:
		return nil
	}
	return s.enqueueNotify(ctx, st, inc.ID+"-"+key, p)
}

// ReportUncleanStop queues a notice that the daemon before this one ended
// without a clean stop, at most one an hour: a daemon that fails at each start
// would else send one every few seconds. lastWrite is its last sign of life.
func (s *Service) ReportUncleanStop(ctx context.Context, lastWrite time.Time, bytesCut int64) error {
	now := s.now()
	msg := fmt.Sprintf("The daemon did not stop cleanly. It wrote its last result at %s and started again at %s.",
		lastWrite.UTC().Format(time.RFC3339), now.Format(time.RFC3339))
	if bytesCut > 0 {
		msg += fmt.Sprintf(" %d bytes of results at the end of the spool were bad and are lost.", bytesCut)
	}
	return s.enqueueNotify(ctx, s.Store, now.Format("restart-2006-01-02T15"), notify.Payload{
		Event: "restart", Monitor: buildinfo.Name, State: domain.StateUnknown, Message: msg, At: now,
	})
}

// enqueueNotify queues p for each enabled channel. key names the event: a
// channel gets one notice for a key, however often this runs.
func (s *Service) enqueueNotify(ctx context.Context, st store.Store, key string, p notify.Payload) error {
	channels, err := st.ListNotifyChannels(ctx)
	if err != nil {
		return err
	}
	payload := string(notify.MarshalPayload(p))
	now := s.now()
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		if err := st.EnqueueOutbox(ctx, domain.NotifyOutboxItem{
			ID: key + "-" + ch.ID, ChannelID: ch.ID, IncidentID: p.IncidentID,
			Payload: payload, NextAttempt: now, CreatedAt: now,
		}); err != nil {
			return fmt.Errorf("enqueue for channel %s: %w", ch.ID, err)
		}
	}
	return nil
}

// MaxOutboxAttempts before dead-letter (no further delivery attempts).
const MaxOutboxAttempts = 8

// DrainOutbox delivers due notification items. Each channel goes on its own, so
// that one that does not answer holds up no other one.
func (s *Service) DrainOutbox(ctx context.Context, reg *notify.Registry) error {
	if reg == nil {
		return nil
	}
	items, err := s.Store.ListDueOutbox(ctx, s.now(), 50)
	if err != nil {
		return err
	}
	byChannel := map[string][]domain.NotifyOutboxItem{}
	for _, item := range items {
		byChannel[item.ChannelID] = append(byChannel[item.ChannelID], item)
	}
	ends := make(chan error)
	for id, items := range byChannel {
		go func() { ends <- s.drainChannel(ctx, reg, id, items) }()
	}
	for range byChannel {
		err = errors.Join(err, <-ends)
	}
	return err
}

// drainChannel sends the items of one channel in turn. After a timeout it leaves
// the rest for the next drain. An error is one of the store, or the end of ctx.
func (s *Service) drainChannel(ctx context.Context, reg *notify.Registry, id string, items []domain.NotifyOutboxItem) error {
	ch, err := s.Store.GetNotifyChannel(ctx, id)
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	send := func([]byte) error { return errors.New("channel missing/disabled") }
	if err == nil && ch.Enabled {
		send = func(payload []byte) error {
			n, err := reg.Get(ch.Type)
			if err != nil {
				return err
			}
			return n.Send(ctx, ch.Params, payload)
		}
	}
	mark := context.WithoutCancel(ctx) // what was sent must be on record, also at a stop
	for _, item := range items {
		// Move the next attempt before the send. While the database can be read
		// and not written, the notice would else go out again at each drain.
		next := s.now().Add(time.Duration(1<<min(item.Attempts, 6)) * time.Minute)
		if err := s.Store.MarkOutboxRetry(ctx, item.ID, item.Attempts, next, item.LastError); err != nil {
			return err
		}
		failure := send([]byte(item.Payload))
		switch {
		case failure == nil:
			err = s.Store.MarkOutboxDelivered(mark, item.ID, s.now())
		case ctx.Err() != nil:
			return ctx.Err() // the daemon stops, and the channel is not to blame
		case item.Attempts+1 >= MaxOutboxAttempts:
			err = s.Store.MarkOutboxDeadLetter(mark, item.ID, s.now(), failure.Error())
		default:
			err = s.Store.MarkOutboxRetry(mark, item.ID, item.Attempts+1, next, failure.Error())
		}
		if err != nil {
			return err
		}
		var netErr net.Error
		if errors.As(failure, &netErr) && netErr.Timeout() {
			return nil
		}
	}
	return nil
}

func (s *Service) UpsertNotifyChannel(ctx context.Context, ch domain.NotifyChannel) (domain.NotifyChannel, error) {
	if err := cmp.Or(domain.CheckText("id", ch.ID), domain.CheckText("name", ch.Name)); err != nil {
		return ch, err
	}
	var old domain.NotifyChannel
	ch.CreatedAt = s.now()
	if ch.ID == "" {
		ch.ID = string(domain.NewID())
	} else {
		var err error
		if old, err = s.Store.GetNotifyChannel(ctx, ch.ID); err == nil {
			ch.CreatedAt = old.CreatedAt
		} else if !store.IsNotFound(err) {
			return ch, err
		}
	}
	if err := keepSecrets(ch.Params, old.Params); err != nil {
		return ch, err
	}
	if err := s.Store.UpsertNotifyChannel(ctx, ch); err != nil {
		return ch, err
	}
	ch.Params = domain.RedactChannel(ch.Params)
	return ch, nil
}

func (s *Service) ListNotifyChannels(ctx context.Context) ([]domain.NotifyChannel, error) {
	chs, err := s.Store.ListNotifyChannels(ctx)
	if err != nil {
		return nil, err
	}
	for i := range chs {
		chs[i].Params = domain.RedactChannel(chs[i].Params)
	}
	return chs, nil
}

func (s *Service) UpsertStatusPage(ctx context.Context, sp domain.StatusPage) (domain.StatusPage, error) {
	sp.Slug = strings.Trim(strings.ToLower(sp.Slug), "/")
	if sp.Slug == "" || sp.Title == "" {
		return sp, domain.Invalidf("slug and title required")
	}
	note := strings.NewReplacer("\n", "", "\r", "", "\t", "").Replace(sp.IncidentNote) // it can have more than one line
	if err := cmp.Or(domain.CheckText("id", sp.ID), domain.CheckText("slug", sp.Slug), domain.CheckText("title", sp.Title),
		domain.CheckText("branding", sp.Branding), domain.CheckText("incident note", note)); err != nil {
		return sp, err
	}
	pages, err := s.Store.ListStatusPages(ctx)
	if err != nil {
		return sp, err
	}
	now := s.now()
	sp.CreatedAt, sp.UpdatedAt = now, now
	for _, old := range pages {
		switch {
		case old.ID == sp.ID:
			sp.CreatedAt = old.CreatedAt
		case old.Slug == sp.Slug:
			return sp, domain.Invalidf("another status page has the slug %q", sp.Slug)
		}
	}
	if sp.ID == "" {
		sp.ID = string(domain.NewID())
	}
	return sp, s.Store.UpsertStatusPage(ctx, sp)
}

func (s *Service) ListStatusPages(ctx context.Context) ([]domain.StatusPage, error) {
	return s.Store.ListStatusPages(ctx)
}

func (s *Service) DeleteStatusPage(ctx context.Context, id string) error {
	return s.Store.DeleteStatusPage(ctx, id)
}

// PublicStatusPage returns a redacted public view. A page that is not public is
// store.ErrNotFound, the same as a page that does not exist.
func (s *Service) PublicStatusPage(ctx context.Context, slug string) (domain.StatusPagePublic, error) {
	sp, err := s.Store.GetStatusPageBySlug(ctx, strings.Trim(strings.ToLower(slug), "/"))
	if err != nil {
		return domain.StatusPagePublic{}, err
	}
	if !sp.Public {
		return domain.StatusPagePublic{}, store.ErrNotFound
	}
	rows, err := s.RecentStatus(ctx)
	if err != nil {
		return domain.StatusPagePublic{}, err
	}
	byID := map[domain.MonitorID]StatusRow{}
	for _, r := range rows {
		byID[r.MonitorID] = r
	}
	out := domain.StatusPagePublic{
		Slug: sp.Slug, Title: sp.Title, Branding: sp.Branding, IncidentNote: sp.IncidentNote,
	}
	for _, id := range sp.MonitorIDs {
		r, ok := byID[id]
		if !ok {
			continue
		}
		if r.Paused {
			r.State = domain.StateUnknown // no check runs, so the last state proves nothing
		}
		out.Monitors = append(out.Monitors, domain.StatusPageMonitor{
			Name: r.Name, State: r.State,
		})
	}
	return out, nil
}

func (s *Service) ListIncidents(ctx context.Context, id domain.MonitorID, limit int) ([]domain.Incident, error) {
	return s.Store.ListIncidents(ctx, id, limit)
}

func (s *Service) ExpireMaintenance(ctx context.Context) ([]domain.MonitorID, error) {
	return s.Store.ClearExpiredMaintenance(ctx, s.now())
}
