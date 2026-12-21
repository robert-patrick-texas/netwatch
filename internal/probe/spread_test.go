package probe

import (
	"context"
	"sync"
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

// scriptProbe returns outcomes[i] for the i-th check. When blockAt is i+1, that
// check signals on started and waits for its context to end.
type scriptProbe struct {
	outcomes []domain.Outcome
	rtts     []int64
	blockAt  int
	started  chan struct{}

	mu        sync.Mutex
	n         int
	deadlines []time.Duration
}

func (s *scriptProbe) Type() domain.CheckType { return domain.CheckICMP }

func (s *scriptProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	s.mu.Lock()
	i := s.n
	s.n++
	if d, ok := ctx.Deadline(); ok {
		s.deadlines = append(s.deadlines, time.Until(d))
	}
	s.mu.Unlock()
	if s.blockAt == i+1 {
		s.started <- struct{}{}
		<-ctx.Done()
		return domain.Observation{Outcome: domain.OutcomeTimeout, Sent: 1, Timeouts: 1}, nil
	}
	out := domain.OutcomeOK
	if i < len(s.outcomes) {
		out = s.outcomes[i]
	}
	o := domain.Observation{Outcome: out, Sent: 1}
	if out == domain.OutcomeOK || out == domain.OutcomeDegraded {
		o.OK = 1
		rtt := int64(time.Millisecond)
		if i < len(s.rtts) {
			rtt = s.rtts[i]
		}
		o.RTTsNs = []int64{rtt}
	}
	if out == domain.OutcomeTimeout {
		o.Timeouts = 1
	}
	if out == domain.OutcomeFail {
		o.Message = "refused"
	}
	return o, nil
}

func fastSpread(n int) domain.MonitorSpec {
	return domain.MonitorSpec{MonitorID: "m", Interval: time.Duration(n) * time.Millisecond, SpreadN: n, Timeout: time.Second}
}

func TestCheckSpreadShutdownMidProbeIsNotATimeout(t *testing.T) {
	p := &scriptProbe{blockAt: 2, started: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-p.started
		cancel()
	}()
	obs, err := CheckSpread(ctx, p, fastSpread(5))
	if err != nil {
		t.Fatal(err)
	}
	if obs.Sent != 1 || obs.OK != 1 || obs.Timeouts != 0 || obs.NeverAttempted != 4 {
		t.Fatalf("sent=%d ok=%d timeouts=%d never=%d", obs.Sent, obs.OK, obs.Timeouts, obs.NeverAttempted)
	}
	if obs.Outcome != domain.OutcomeOK {
		t.Fatalf("outcome=%s: the attempted probe passed", obs.Outcome)
	}
}

func TestCheckSpreadCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	obs, err := CheckSpread(ctx, &scriptProbe{}, fastSpread(3))
	if err != nil {
		t.Fatal(err)
	}
	if obs.Sent != 0 || obs.NeverAttempted != 3 || obs.Outcome != domain.OutcomeError {
		t.Fatalf("%+v", obs)
	}
}

func TestCheckSpreadDocLossExample(t *testing.T) {
	// MEASUREMENT.md: sent=5, ok=3, timeouts=2 → loss 40%, RTTs for 3 successes only, degraded.
	p := &scriptProbe{outcomes: []domain.Outcome{
		domain.OutcomeOK, domain.OutcomeTimeout, domain.OutcomeOK, domain.OutcomeTimeout, domain.OutcomeOK}}
	obs, err := CheckSpread(context.Background(), p, fastSpread(5))
	if err != nil {
		t.Fatal(err)
	}
	if obs.Sent != 5 || obs.OK != 3 || obs.Timeouts != 2 || obs.NeverAttempted != 0 || len(obs.RTTsNs) != 3 {
		t.Fatalf("%+v", obs)
	}
	if loss := float64(obs.Sent-obs.OK) / float64(obs.Sent); loss != 0.4 {
		t.Fatalf("loss=%v", loss)
	}
	if obs.Outcome != domain.OutcomeDegraded {
		t.Fatalf("outcome=%s", obs.Outcome)
	}
}

func TestCheckSpreadDegradedProbesKeepDegraded(t *testing.T) {
	// Every probe answers, but each says degraded (a TLS certificate near expiry).
	p := &scriptProbe{
		outcomes: []domain.Outcome{domain.OutcomeDegraded, domain.OutcomeDegraded, domain.OutcomeDegraded},
		rtts:     []int64{10e6, 20e6, 15e6},
	}
	obs, err := CheckSpread(context.Background(), p, fastSpread(3))
	if err != nil {
		t.Fatal(err)
	}
	if obs.Outcome != domain.OutcomeDegraded {
		t.Fatalf("outcome=%s, want degraded", obs.Outcome)
	}
	if obs.JitterNs != JitterNs(obs.RTTsNs) || obs.JitterNs == 0 {
		t.Fatalf("jitter=%d, want %d over rtts %v", obs.JitterNs, JitterNs(obs.RTTsNs), obs.RTTsNs)
	}
}

func TestCheckSpreadClassify(t *testing.T) {
	T, F, OK := domain.OutcomeTimeout, domain.OutcomeFail, domain.OutcomeOK
	cases := []struct {
		name string
		outs []domain.Outcome
		want domain.Outcome
	}{
		{"all ok", []domain.Outcome{OK, OK, OK}, domain.OutcomeOK},
		{"all timeout", []domain.Outcome{T, T, T}, domain.OutcomeTimeout},
		{"fail and timeout", []domain.Outcome{F, T, T}, domain.OutcomeFail},
		{"one lost", []domain.Outcome{OK, F, OK}, domain.OutcomeDegraded},
	}
	for _, c := range cases {
		obs, err := CheckSpread(context.Background(), &scriptProbe{outcomes: c.outs}, fastSpread(3))
		if err != nil {
			t.Fatal(err)
		}
		if obs.Outcome != c.want {
			t.Errorf("%s: outcome=%s want %s", c.name, obs.Outcome, c.want)
		}
	}
	if got := classifySpread(domain.Observation{CollectorSelf: true, Sent: 3}); got != domain.OutcomeError {
		t.Errorf("collector error: %s", got)
	}
}

func TestCheckSpreadSingleAndDefaults(t *testing.T) {
	p := &scriptProbe{}
	obs, err := CheckSpread(context.Background(), p, domain.MonitorSpec{SpreadN: 1})
	if err != nil || obs.Sent != 1 || p.n != 1 {
		t.Fatalf("spread 1 must run one plain check: %+v n=%d", obs, p.n)
	}
	// No timeout: each probe gets interval/n, at least 500ms.
	p = &scriptProbe{}
	if _, err := CheckSpread(context.Background(), p, domain.MonitorSpec{SpreadN: 2, Interval: 2 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	for _, d := range p.deadlines {
		if d > 500*time.Millisecond || d < 400*time.Millisecond {
			t.Fatalf("per-probe deadline %v, want about 500ms", d)
		}
	}
}

func TestJitterNsRFC3550(t *testing.T) {
	// J1 = (10ms-0)/16 = 625000; J2 = 625000 + (5ms-625000)/16 = 898437 (integer ns).
	if j := JitterNs([]int64{10e6, 20e6, 15e6}); j != 898437 {
		t.Fatalf("jitter=%d want 898437", j)
	}
	if JitterNs(nil) != 0 || JitterNs([]int64{5e6}) != 0 {
		t.Fatal("fewer than two RTTs must give 0")
	}
	if JitterNs([]int64{7e6, 7e6, 7e6}) != 0 {
		t.Fatal("steady RTTs must give 0")
	}
}
