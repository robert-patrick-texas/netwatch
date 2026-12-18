package spool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"netwatch/internal/domain"
)

const (
	magic          = "NWSP"
	defaultCap     = 4 << 30 // 4 GiB
	headroom       = 1 << 20 // 1 MiB
	frameHeaderLen = 4 + 8 + 4
	frameCRCLen    = 4
)

// CheckpointMeta is stored atomically as checkpoint.json.
type CheckpointMeta struct {
	Seq uint64               `json:"seq"`
	ID  domain.ObservationID `json:"id"`
}

// Options configures Open.
type Options struct {
	Capacity  int64
	SyncEvery time.Duration
}

// Spool is a framed append-only observation log with capacity, CRC, and contiguous checkpoints.
type Spool struct {
	dir       string
	capacity  int64
	mu        sync.Mutex
	f         *os.File
	path      string
	size      int64
	lastSync  time.Time
	syncEvery time.Duration
	nextSeq   uint64
	check     CheckpointMeta
	// seqByID maps observation id → seq for Commit
	seqByID map[domain.ObservationID]uint64
	// committed holds DB-acked seqs waiting for contiguous advance
	committed map[uint64]domain.ObservationID
	degraded  bool
	full      bool
	gap       bool
	stopSync  chan struct{}
	syncWG    sync.WaitGroup
}

// Open creates or opens a spool directory.
func Open(dir string, opts *Options) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	capBytes := int64(defaultCap)
	syncEvery := time.Second
	if opts != nil {
		if opts.Capacity > 0 {
			capBytes = opts.Capacity
		}
		if opts.SyncEvery > 0 {
			syncEvery = opts.SyncEvery
		}
	}
	path := filepath.Join(dir, "observations.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, err
	}
	s := &Spool{
		dir: dir, capacity: capBytes, f: f, path: path,
		syncEvery: syncEvery,
		seqByID:   make(map[domain.ObservationID]uint64),
		committed: make(map[uint64]domain.ObservationID),
		stopSync:  make(chan struct{}),
	}
	if err := s.recoverOnOpen(); err != nil {
		_ = f.Close()
		return nil, err
	}
	s.syncWG.Add(1)
	go s.syncLoop()
	return s, nil
}

func (s *Spool) recoverOnOpen() error {
	if b, err := os.ReadFile(filepath.Join(s.dir, "checkpoint.json")); err == nil {
		_ = json.Unmarshal(b, &s.check)
	}
	fi, err := s.f.Stat()
	if err != nil {
		return err
	}
	s.size = fi.Size()
	var lastGood int64
	var maxSeq uint64
	off := int64(0)
	for {
		var hdr [frameHeaderLen]byte
		n, err := s.f.ReadAt(hdr[:], off)
		if n == 0 && (err == io.EOF || err == nil) {
			break
		}
		if n < frameHeaderLen {
			_ = s.f.Truncate(lastGood)
			s.size = lastGood
			break
		}
		if string(hdr[0:4]) != magic {
			// Zero-filled or torn tail: truncate to last good frame.
			// All-zero header at offset 0 (empty reclaim + power loss) is treated as
			// an empty log, not fatal corruption — daemon can start cleanly.
			allZero := true
			for _, b := range hdr[:] {
				if b != 0 {
					allZero = false
					break
				}
			}
			_ = s.f.Truncate(lastGood)
			s.size = lastGood
			if lastGood == 0 && off == 0 && !allZero {
				s.degraded = true
				return fmt.Errorf("spool corrupt magic at %d", off)
			}
			break
		}
		seq := binary.BigEndian.Uint64(hdr[4:12])
		plen := binary.BigEndian.Uint32(hdr[12:16])
		frameLen := int64(frameHeaderLen) + int64(plen) + frameCRCLen
		buf := make([]byte, plen+frameCRCLen)
		n2, err := s.f.ReadAt(buf, off+int64(frameHeaderLen))
		if err != nil || n2 < len(buf) {
			_ = s.f.Truncate(lastGood)
			s.size = lastGood
			break
		}
		want := binary.BigEndian.Uint32(buf[plen:])
		crcIn := append(append([]byte{}, hdr[:]...), buf[:plen]...)
		if crc32.ChecksumIEEE(crcIn) != want {
			_ = s.f.Truncate(lastGood)
			s.size = lastGood
			break
		}
		var obs domain.Observation
		if err := json.Unmarshal(buf[:plen], &obs); err != nil {
			_ = s.f.Truncate(lastGood)
			s.size = lastGood
			break
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		if seq > s.check.Seq {
			s.seqByID[obs.ID] = seq
		}
		lastGood = off + frameLen
		off = lastGood
	}
	s.size = lastGood
	if _, err := s.f.Seek(s.size, io.SeekStart); err != nil {
		return err
	}
	// After Reclaim empties the log, maxSeq is 0 but checkpoint may be high —
	// never reuse seqs ≤ checkpoint or Replay/Reclaim will skip new records.
	base := maxSeq
	if s.check.Seq > base {
		base = s.check.Seq
	}
	s.nextSeq = base + 1
	if s.nextSeq == 0 {
		s.nextSeq = 1
	}
	return nil
}

func (s *Spool) syncLoop() {
	defer s.syncWG.Done()
	t := time.NewTicker(s.syncEvery)
	defer t.Stop()
	for {
		select {
		case <-s.stopSync:
			return
		case <-t.C:
			_ = s.Sync()
		}
	}
}

// Close stops the sync loop and closes the file.
func (s *Spool) Close() error {
	select {
	case <-s.stopSync:
	default:
		close(s.stopSync)
	}
	s.syncWG.Wait()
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

// Accept appends an observation. Unsynced tail may be at risk until Sync.
func (s *Spool) Accept(_ context.Context, obs domain.Observation) (domain.ObservationID, error) {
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
	need := int64(frameHeaderLen + len(payload) + frameCRCLen)
	usable := s.usableCapacity()
	if s.size+need > usable {
		s.full = true
		s.gap = true
		s.degraded = true
		return "", fmt.Errorf("spool full")
	}
	seq := s.nextSeq
	s.nextSeq++
	var hdr [frameHeaderLen]byte
	copy(hdr[0:4], magic)
	binary.BigEndian.PutUint64(hdr[4:12], seq)
	binary.BigEndian.PutUint32(hdr[12:16], uint32(len(payload)))
	crcIn := append(append([]byte{}, hdr[:]...), payload...)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(crcIn))

	if _, err := s.f.Write(hdr[:]); err != nil {
		s.degraded = true
		return "", err
	}
	if _, err := s.f.Write(payload); err != nil {
		s.degraded = true
		return "", err
	}
	if _, err := s.f.Write(crcBuf[:]); err != nil {
		s.degraded = true
		return "", err
	}
	s.size += need
	s.seqByID[obs.ID] = seq
	s.full = false
	return obs.ID, nil
}

// Commit marks an observation DB-acked and advances the contiguous checkpoint.
func (s *Spool) Commit(_ context.Context, id domain.ObservationID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	seq, ok := s.seqByID[id]
	if !ok {
		return nil // idempotent
	}
	s.committed[seq] = id
	delete(s.seqByID, id)
	for {
		next := s.check.Seq + 1
		oid, ok := s.committed[next]
		if !ok {
			break
		}
		s.check.Seq = next
		s.check.ID = oid
		delete(s.committed, next)
	}
	return s.writeCheckpointLocked()
}

func (s *Spool) writeCheckpointLocked() error {
	b, err := json.Marshal(s.check)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "checkpoint.json.tmp")
	final := filepath.Join(s.dir, "checkpoint.json")
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	tf, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err == nil {
		_ = tf.Sync()
		_ = tf.Close()
	}
	return os.Rename(tmp, final)
}

// Checkpoint returns the contiguous committed metadata.
func (s *Spool) Checkpoint() CheckpointMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.check
}

// Degraded reports sync/write/capacity failures.
func (s *Spool) Degraded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.degraded
}

// Full reports capacity exhaustion.
func (s *Spool) Full() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.full
}

// GapExposed is true after a capacity refuse until space returns via reclaim.
func (s *Spool) GapExposed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gap
}

// Replay returns observations with seq > checkpoint (uncommitted tail).
func (s *Spool) Replay(_ context.Context) ([]domain.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []domain.Observation
	off := int64(0)
	for {
		var hdr [frameHeaderLen]byte
		n, err := f.ReadAt(hdr[:], off)
		if n < frameHeaderLen {
			break
		}
		if string(hdr[0:4]) != magic {
			return out, fmt.Errorf("spool corrupt magic")
		}
		seq := binary.BigEndian.Uint64(hdr[4:12])
		plen := binary.BigEndian.Uint32(hdr[12:16])
		buf := make([]byte, plen+frameCRCLen)
		if _, err := f.ReadAt(buf, off+int64(frameHeaderLen)); err != nil {
			break
		}
		want := binary.BigEndian.Uint32(buf[plen:])
		crcIn := append(append([]byte{}, hdr[:]...), buf[:plen]...)
		if crc32.ChecksumIEEE(crcIn) != want {
			break
		}
		var obs domain.Observation
		if err := json.Unmarshal(buf[:plen], &obs); err != nil {
			return out, err
		}
		if seq > s.check.Seq {
			out = append(out, obs)
		}
		off += int64(frameHeaderLen) + int64(plen) + frameCRCLen
		_ = err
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
	if err := s.f.Sync(); err != nil {
		s.degraded = true
		return err
	}
	s.lastSync = time.Now()
	return nil
}

// Reclaim truncates the log prefix through the contiguous checkpoint by rewriting the tail.
// For M2 tests with small files this is acceptable; production may use a segment scheme later.
func (s *Spool) Reclaim(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.check.Seq == 0 {
		return nil
	}
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	var keep []byte
	off := int64(0)
	for {
		var hdr [frameHeaderLen]byte
		n, err := f.ReadAt(hdr[:], off)
		if n < frameHeaderLen {
			break
		}
		seq := binary.BigEndian.Uint64(hdr[4:12])
		plen := binary.BigEndian.Uint32(hdr[12:16])
		frameLen := int64(frameHeaderLen) + int64(plen) + frameCRCLen
		frame := make([]byte, frameLen)
		if _, err := f.ReadAt(frame, off); err != nil {
			break
		}
		if seq > s.check.Seq {
			keep = append(keep, frame...)
		}
		off += frameLen
		_ = err
	}
	tmp := s.path + ".rewr"
	if err := os.WriteFile(tmp, keep, 0o640); err != nil {
		return err
	}
	_ = s.f.Close()
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	nf, err := os.OpenFile(s.path, os.O_RDWR, 0o640)
	if err != nil {
		return err
	}
	s.f = nf
	s.size = int64(len(keep))
	if _, err := s.f.Seek(s.size, io.SeekStart); err != nil {
		return err
	}
	if s.size < s.usableCapacity() {
		s.full = false
		s.gap = false
	}
	return nil
}

// usableCapacity reserves headroom for recovery metadata, scaled for small test capacities.
func (s *Spool) usableCapacity() int64 {
	h := int64(headroom)
	if s.capacity < 4*h {
		h = s.capacity / 4
	}
	if h < 64 {
		h = 64
	}
	usable := s.capacity - h
	if usable < 1 {
		usable = s.capacity
	}
	return usable
}

// Size returns current log bytes.
func (s *Spool) Size() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.size
}
