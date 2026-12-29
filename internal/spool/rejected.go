package spool

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"netwatch/internal/domain"
)

const (
	rejectedName    = "rejected.jsonl"
	rejectedOldName = "rejected.1.jsonl"
)

// rejectedCap limits each of the two files of rejected results. Tests lower it.
var rejectedCap int64 = 16 << 20

// rejection is one line of rejected.jsonl.
type rejection struct {
	At          time.Time          `json:"at"`
	Error       string             `json:"error"`
	Observation domain.Observation `json:"observation"`
}

// SetAside writes a result that the database refuses to rejected.jsonl, then
// commits it, so that it does not hold the checkpoint for ever. When the write
// fails, the result stays in the log.
func (s *Spool) SetAside(obs domain.Observation, reason error, at time.Time) error {
	line, err := json.Marshal(rejection{at.UTC(), reason.Error(), obs})
	if err != nil {
		return err
	}
	s.mu.Lock()
	_, ok := s.waiting[obs.ID]
	if ok {
		if err = s.appendRejected(append(line, '\n')); err == nil {
			s.check.Rejected++
			s.checkMoved = true
		}
	}
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("spool: set a result aside: %w", err)
	}
	s.Commit(obs.ID)
	return s.Sync() // keep the count, and do not set the result aside twice after a crash
}

// appendRejected adds one line and syncs it. A full file becomes
// rejected.1.jsonl, in place of the one before it.
func (s *Spool) appendRejected(line []byte) error {
	path := filepath.Join(s.dir, rejectedName)
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 && fi.Size()+int64(len(line)) > rejectedCap {
		if err := os.Rename(path, filepath.Join(s.dir, rejectedOldName)); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	// A crash can leave half a line. Start a new one, so that only that line is bad.
	size, last := fi.Size(), []byte{'\n'}
	if size > 0 {
		if _, err := f.ReadAt(last, size-1); err != nil {
			return err
		}
	}
	if last[0] != '\n' {
		line = append([]byte{'\n'}, line...)
	}
	if _, err = f.WriteAt(line, size); err == nil {
		err = f.Sync()
	}
	if err != nil {
		_ = f.Truncate(size)
		return err
	}
	return syncDir(s.dir)
}
