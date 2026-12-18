package spool

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestAcceptCommitReplayContiguous(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, &Options{Capacity: 1 << 20, SyncEvery: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	a := domain.Observation{ID: "a", MonitorID: "m1", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(), Sent: 1, OK: 1}
	b := domain.Observation{ID: "b", MonitorID: "m1", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(), Sent: 1, OK: 1}
	if _, err := s.Accept(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	_ = s.Sync()
	// Commit B before A — checkpoint must not skip A
	if err := s.Commit(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	if s.Checkpoint().Seq != 0 {
		t.Fatalf("checkpoint advanced early: %+v", s.Checkpoint())
	}
	pending, err := s.Replay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("want both pending, got %d", len(pending))
	}
	if err := s.Commit(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if s.Checkpoint().Seq != 2 {
		t.Fatalf("want contiguous seq=2 got %+v", s.Checkpoint())
	}
	pending, err = s.Replay(context.Background())
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after commit=%v err=%v", pending, err)
	}
}

func TestAllZeroLogOpensEmpty(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "observations.log")
	if err := os.WriteFile(p, make([]byte, 64), 0o640); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, &Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatalf("all-zero log should open: %v", err)
	}
	defer s.Close()
	pending, err := s.Replay(context.Background())
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	id, err := s.Accept(context.Background(), domain.Observation{
		ID: "fresh", MonitorID: "m", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(),
	})
	if err != nil || id != "fresh" {
		t.Fatalf("accept after zero log: id=%s err=%v", id, err)
	}
}

func TestZeroFilledTornTailOpens(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, &Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	obs := domain.Observation{ID: "z", MonitorID: "m", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC()}
	if _, err := s.Accept(context.Background(), obs); err != nil {
		t.Fatal(err)
	}
	_ = s.Sync()
	_ = s.Close()

	p := filepath.Join(dir, "observations.log")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(make([]byte, 64)) // zero-filled torn tail
	_ = f.Close()

	s2, err := Open(dir, &Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatalf("zero torn tail should open: %v", err)
	}
	defer s2.Close()
	pending, err := s2.Replay(context.Background())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
}

func TestNextSeqSurvivesReclaimRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, &Options{Capacity: 1 << 20, SyncEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	var last domain.ObservationID
	for i := 0; i < 3; i++ {
		id := domain.ObservationID(domain.NewID())
		last = id
		if _, err := s.Accept(context.Background(), domain.Observation{
			ID: id, MonitorID: "m", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Commit(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	cp := s.Checkpoint().Seq
	if err := s.Reclaim(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2, err := Open(dir, &Options{Capacity: 1 << 20, SyncEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	newID := domain.ObservationID(domain.NewID())
	if _, err := s2.Accept(context.Background(), domain.Observation{
		ID: newID, MonitorID: "m", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(), Message: "after-reclaim",
	}); err != nil {
		t.Fatal(err)
	}
	_ = s2.Sync()
	pending, err := s2.Replay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, o := range pending {
		if o.ID == newID {
			found = true
		}
		if o.ID == last {
			t.Fatal("reclaimed id should not reappear")
		}
	}
	if !found {
		t.Fatalf("new obs not in replay (checkpoint=%d pending=%d)", cp, len(pending))
	}
}

func TestTornTailTruncated(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, &Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	obs := domain.Observation{ID: "x", MonitorID: "m", Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC()}
	if _, err := s.Accept(context.Background(), obs); err != nil {
		t.Fatal(err)
	}
	_ = s.Sync()
	_ = s.Close()

	// Append garbage torn bytes
	p := filepath.Join(dir, "observations.log")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("NWSP\x00\x00torn"))
	_ = f.Close()

	s2, err := Open(dir, &Options{Capacity: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	pending, err := s2.Replay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// No checkpoint → full record still there
	if len(pending) != 1 {
		t.Fatalf("got %d", len(pending))
	}
}

func TestReclaimAfterCommit(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, &Options{Capacity: 1 << 20, SyncEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		obs := domain.Observation{
			ID: domain.ObservationID(domain.NewID()), MonitorID: "m",
			Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(),
		}
		id, err := s.Accept(context.Background(), obs)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Commit(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Sync()
	before := s.Size()
	if err := s.Reclaim(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.Size() >= before && before > 0 {
		// All committed → reclaim should shrink to empty/near-empty
		if s.Size() != 0 {
			t.Fatalf("size before=%d after=%d", before, s.Size())
		}
	}
	pending, err := s.Replay(context.Background())
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	_ = s.Close()
}

func TestCapacityRefuse(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, &Options{Capacity: 2048, SyncEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	payload := make([]byte, 400)
	for i := range payload {
		payload[i] = 'x'
	}
	var n int
	for i := 0; i < 20; i++ {
		obs := domain.Observation{
			ID: domain.ObservationID(domain.NewID()), MonitorID: "m",
			Outcome: domain.OutcomeOK, FinishedAt: time.Now().UTC(),
			Message: string(payload),
		}
		if _, err := s.Accept(context.Background(), obs); err != nil {
			if !s.Full() {
				t.Fatalf("expected full flag: %v", err)
			}
			n = i
			break
		}
	}
	if n == 0 {
		t.Fatal("expected capacity refuse")
	}
}
