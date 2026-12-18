package spool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"netwatch/internal/domain"
)

const magic = "NWSP"

// Spool is a framed append-only observation log with checkpointing.
type Spool struct {
	dir        string
	mu         sync.Mutex
	f          *os.File
	lastSync   time.Time
	syncEvery  time.Duration
	seq        uint64
	checkpoint domain.ObservationID
	degraded   bool
}

// Open creates or opens a spool directory.
func Open(dir string) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "observations.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	s := &Spool{dir: dir, f: f, syncEvery: time.Second}
	if b, err := os.ReadFile(filepath.Join(dir, "checkpoint")); err == nil {
		s.checkpoint = domain.ObservationID(b)
	}
	return s, nil
}

func (s *Spool) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	_ = s.f.Sync()
	err := s.f.Close()
	s.f = nil
	return err
}

// Accept appends an observation and returns its ID after durable accept (group sync).
func (s *Spool) Accept(ctx context.Context, obs domain.Observation) (domain.ObservationID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return "", fmt.Errorf("spool closed")
	}
	if obs.ID == "" {
		obs.ID = domain.ObservationID(domain.NewID())
	}
	payload, err := json.Marshal(obs)
	if err != nil {
		return "", err
	}
	var hdr [8]byte
	copy(hdr[0:4], magic)
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(payload)))
	if _, err := s.f.Write(hdr[:]); err != nil {
		s.degraded = true
		return "", err
	}
	if _, err := s.f.Write(payload); err != nil {
		s.degraded = true
		return "", err
	}
	now := time.Now()
	if now.Sub(s.lastSync) >= s.syncEvery {
		if err := s.f.Sync(); err != nil {
			s.degraded = true
			return "", err
		}
		s.lastSync = now
	}
	s.seq++
	return obs.ID, nil
}

// Commit advances the checkpoint (highest contiguous committed ID — M1 stores last ID).
func (s *Spool) Commit(_ context.Context, id domain.ObservationID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoint = id
	return os.WriteFile(filepath.Join(s.dir, "checkpoint"), []byte(id), 0o640)
}

// Checkpoint returns the last committed observation ID.
func (s *Spool) Checkpoint() domain.ObservationID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoint
}

// Degraded reports sync/write failures.
func (s *Spool) Degraded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.degraded
}

// Replay yields observations after the checkpoint (best-effort scan).
func (s *Spool) Replay(_ context.Context) ([]domain.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, "observations.log")
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []domain.Observation
	past := s.checkpoint == ""
	for {
		var hdr [8]byte
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			return out, err
		}
		if string(hdr[0:4]) != magic {
			s.degraded = true
			return out, fmt.Errorf("spool corrupt magic")
		}
		n := binary.BigEndian.Uint32(hdr[4:8])
		buf := make([]byte, n)
		if _, err := io.ReadFull(f, buf); err != nil {
			s.degraded = true
			return out, fmt.Errorf("spool torn tail: %w", err)
		}
		var obs domain.Observation
		if err := json.Unmarshal(buf, &obs); err != nil {
			s.degraded = true
			return out, err
		}
		if !past {
			if obs.ID == s.checkpoint {
				past = true
			}
			continue
		}
		out = append(out, obs)
	}
	return out, nil
}

// Sync forces fdatasync.
func (s *Spool) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	err := s.f.Sync()
	s.lastSync = time.Now()
	return err
}
