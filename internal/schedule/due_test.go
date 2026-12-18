package schedule

import (
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestCurrentSlot_Advances(t *testing.T) {
	id := domain.MonitorID("m-test")
	interval := 10 * time.Second
	phase := phaseOffset(id, interval)
	start := time.Unix(0, (time.Unix(1_700_000_000, 0).UnixNano()/int64(interval))*int64(interval)+phase)

	s0 := currentSlot(id, start, interval)
	sMid := currentSlot(id, start.Add(5*time.Second), interval)
	sNext := currentSlot(id, start.Add(interval), interval)
	if sMid != s0 {
		t.Fatalf("mid-slot should same index: %d vs %d", s0, sMid)
	}
	if sNext != s0+1 {
		t.Fatalf("next slot want %d got %d", s0+1, sNext)
	}
}

func TestCurrentSlot_NoStarvationAcrossPhases(t *testing.T) {
	// With a 200ms tick sampling, every monitor must eventually see a slot advance
	// regardless of phase (unlike a 150ms-at-start window).
	interval := 10 * time.Second
	now := time.Unix(1_700_000_000, 0).UTC()
	for i := 0; i < 64; i++ {
		id := domain.MonitorID(string(rune('a'+i%26)) + string(rune('0'+i/26)))
		s1 := currentSlot(id, now, interval)
		s2 := currentSlot(id, now.Add(interval+time.Millisecond), interval)
		if s2 <= s1 {
			t.Fatalf("id %s slot did not advance: %d -> %d", id, s1, s2)
		}
	}
}
