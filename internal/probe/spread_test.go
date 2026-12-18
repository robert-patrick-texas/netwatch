package probe

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"netwatch/internal/domain"
)

type stubProbe struct {
	n      atomic.Int64
	delay  time.Duration
	failAt int // 1-based attempt that fails; 0 = none
}

func (s *stubProbe) Type() domain.CheckType { return domain.CheckHTTP }

func (s *stubProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	n := int(s.n.Add(1))
	if s.delay > 0 {
		select {
		case <-ctx.Done():
			return domain.Observation{Outcome: domain.OutcomeTimeout, Sent: 1, Timeouts: 1}, ctx.Err()
		case <-time.After(s.delay):
		}
	}
	if s.failAt > 0 && n == s.failAt {
		return domain.Observation{Outcome: domain.OutcomeTimeout, Sent: 1, Timeouts: 1}, nil
	}
	return domain.Observation{
		Outcome: domain.OutcomeOK, Sent: 1, OK: 1,
		RTTsNs: []int64{int64(n) * time.Millisecond.Nanoseconds()},
	}, nil
}

func TestCheckSpreadPartialLoss(t *testing.T) {
	p := &stubProbe{failAt: 2}
	obs, err := CheckSpread(context.Background(), p, domain.MonitorSpec{
		MonitorID: "m", Type: domain.CheckHTTP, Target: "x",
		Interval: 50 * time.Millisecond, SpreadN: 3, Timeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Sent != 3 || obs.OK != 2 || obs.Timeouts != 1 {
		t.Fatalf("sent=%d ok=%d timeouts=%d", obs.Sent, obs.OK, obs.Timeouts)
	}
	if obs.Outcome != domain.OutcomeDegraded {
		t.Fatalf("outcome=%s", obs.Outcome)
	}
	if len(obs.RTTsNs) != 2 {
		t.Fatalf("rtts=%v", obs.RTTsNs)
	}
	if obs.JitterNs <= 0 {
		t.Fatalf("expected positive jitter, got %d", obs.JitterNs)
	}
}

func TestCheckSpreadCancelNeverAttempted(t *testing.T) {
	p := &stubProbe{delay: 30 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	obs, err := CheckSpread(ctx, p, domain.MonitorSpec{
		MonitorID: "m", Interval: 200 * time.Millisecond, SpreadN: 5, Timeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if obs.NeverAttempted == 0 && obs.Sent >= 5 {
		t.Fatalf("expected partial window: %+v", obs)
	}
	if obs.Sent+obs.NeverAttempted != 5 {
		t.Fatalf("sent+never=%d want 5: %+v", obs.Sent+obs.NeverAttempted, obs)
	}
}

func TestJitterNsRFC3550(t *testing.T) {
	rtts := []int64{10e6, 20e6, 15e6}
	j := JitterNs(rtts)
	if j <= 0 {
		t.Fatalf("jitter=%d", j)
	}
}
