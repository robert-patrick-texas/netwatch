package domain

import (
	"testing"
	"time"
)

func TestApplyObservation_FailThenRecover(t *testing.T) {
	var s AlertState
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	obs := func(i int, o Outcome) Observation {
		return Observation{
			MonitorID:  "m1",
			FinishedAt: base.Add(time.Duration(i) * time.Minute),
			Outcome:    o,
		}
	}
	for i := 0; i < 2; i++ {
		s = ApplyObservation(s, obs(i, OutcomeFail), 3, 2)
		if s.State == StateDown {
			t.Fatalf("down too early at %d", i)
		}
	}
	s = ApplyObservation(s, obs(2, OutcomeFail), 3, 2)
	if s.State != StateDown {
		t.Fatalf("want down, got %s", s.State)
	}
	s = ApplyObservation(s, obs(3, OutcomeOK), 3, 2)
	if s.State != StateDown {
		t.Fatalf("still down after 1 ok, got %s", s.State)
	}
	s = ApplyObservation(s, obs(4, OutcomeOK), 3, 2)
	if s.State != StateHealthy {
		t.Fatalf("want healthy, got %s", s.State)
	}
}

func TestApplyObservation_Degraded(t *testing.T) {
	s := AlertState{State: StateHealthy}
	s = ApplyObservation(s, Observation{Outcome: OutcomeDegraded, FinishedAt: time.Now()}, 3, 2)
	if s.State != StateDegraded {
		t.Fatalf("got %s", s.State)
	}
}
