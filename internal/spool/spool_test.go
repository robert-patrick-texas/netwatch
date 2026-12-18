package spool

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/domain"
)

func TestAcceptCommitReplay(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	obs := domain.Observation{
		ID: "obs1", MonitorID: "m1", Outcome: domain.OutcomeOK,
		FinishedAt: time.Now().UTC(), Sent: 1, OK: 1,
	}
	id, err := s.Accept(context.Background(), obs)
	if err != nil || id != "obs1" {
		t.Fatalf("accept %v %v", id, err)
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	// second obs uncommitted
	obs2 := obs
	obs2.ID = "obs2"
	if _, err := s.Accept(context.Background(), obs2); err != nil {
		t.Fatal(err)
	}
	_ = s.Sync()
	_ = s.Close()

	s2, err := Open(filepath.Join(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	pending, err := s2.Replay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != "obs2" {
		t.Fatalf("pending=%v", pending)
	}
}
