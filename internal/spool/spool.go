package spool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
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
	// truncated counts the bytes the last open cut from a bad tail.
	truncated int64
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

var (
	errBadMagic = errors.New("spool: bad frame magic")
	errTorn     = errors.New("spool: torn frame")
)

// readFrame reads the whole frame at off; limit is the end of the data.
// It returns io.EOF at limit, errBadMagic when the header does not start with
// the magic, and errTorn when the frame is short, runs past limit, or fails
// its CRC. It never allocates more than the data left before limit.
func readFrame(r io.ReaderAt, off, limit int64) (hdr [frameHeaderLen]byte, seq uint64, frame []byte, err error) {
	if off >= limit {
		return hdr, 0, nil, io.EOF
	}
	if limit-off < frameHeaderLen {
		return hdr, 0, nil, errTorn
	}
	if n, _ := r.ReadAt(hdr[:], off); n < frameHeaderLen {
		return hdr, 0, nil, errTorn
	}
	if string(hdr[0:4]) != magic {
		return hdr, 0, nil, errBadMagic
	}
	seq = binary.BigEndian.Uint64(hdr[4:12])
	plen := int64(binary.BigEndian.Uint32(hdr[12:16]))
	frameLen := frameHeaderLen + plen + frameCRCLen
	if frameLen > limit-off {
		return hdr, 0, nil, errTorn
	}
	frame = make([]byte, frameLen)
	if _, err := r.ReadAt(frame, off); err != nil {
		return hdr, 0, nil, errTorn
	}
	body := frame[:frameHeaderLen+plen]
	if crc32.ChecksumIEEE(body) != binary.BigEndian.Uint32(frame[frameHeaderLen+plen:]) {
		return hdr, 0, nil, errTorn
	}
	return hdr, seq, frame, nil
}

func framePayload(frame []byte) []byte {
	return frame[frameHeaderLen : len(frame)-frameCRCLen]
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func (s *Spool) recoverOnOpen() error {
	// A missing or unreadable checkpoint counts as 0: every frame replays.
	// Replay is safe to repeat, as the store ignores a known observation ID.
	if b, err := os.ReadFile(filepath.Join(s.dir, "checkpoint.json")); err == nil {
		_ = json.Unmarshal(b, &s.check)
	}
	fi, err := s.f.Stat()
	if err != nil {
		return err
	}
	limit := fi.Size()
	var lastGood int64
	var maxSeq, firstSeq uint64
	for {
		hdr, seq, frame, err := readFrame(s.f, lastGood, limit)
		if err == io.EOF {
			break
		}
		if errors.Is(err, errBadMagic) && lastGood == 0 && !allZero(hdr[:]) {
			// Not a spool at all: refuse, and keep the file for the operator.
			s.degraded = true
			return fmt.Errorf("spool corrupt magic at 0 in %s", s.path)
		}
		if err != nil {
			break // a torn, zero-filled or bad tail: cut below
		}
		var obs domain.Observation
		if err := json.Unmarshal(framePayload(frame), &obs); err != nil {
			break
		}
		if firstSeq == 0 {
			firstSeq = seq
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		if seq > s.check.Seq {
			s.seqByID[obs.ID] = seq
		}
		lastGood += int64(len(frame))
	}
	if lastGood < limit {
		if err := s.f.Truncate(lastGood); err != nil {
			return fmt.Errorf("spool truncate bad tail: %w", err)
		}
		s.truncated = limit - lastGood
	}
	s.size = lastGood
	if _, err := s.f.Seek(s.size, io.SeekStart); err != nil {
		return err
	}
	// Reclaim drops only frames at or below the checkpoint. So when the first
	// frame left is above checkpoint+1 (the checkpoint file was lost), every
	// frame before it was committed. Without this, the checkpoint could never
	// advance again, and Reclaim could never free space.
	if firstSeq > s.check.Seq+1 {
		s.check = CheckpointMeta{Seq: firstSeq - 1}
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

// Truncated returns the bytes that Open cut from a torn or bad tail of the log.
// Frames in those bytes are lost. Zero means the log was clean.
func (s *Spool) Truncated() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.truncated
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
	var hdr [frameHeaderLen]byte
	copy(hdr[0:4], magic)
	binary.BigEndian.PutUint64(hdr[4:12], seq)
	binary.BigEndian.PutUint32(hdr[12:16], uint32(len(payload)))
	crcIn := append(append([]byte{}, hdr[:]...), payload...)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(crcIn))

	frame := make([]byte, 0, need)
	frame = append(frame, hdr[:]...)
	frame = append(frame, payload...)
	frame = append(frame, crcBuf[:]...)
	if _, err := s.f.Write(frame); err != nil {
		s.degraded = true
		// Cut a partial frame, so later frames do not sit behind a torn one.
		// The seq is not used, so the checkpoint can still advance past it.
		_ = s.f.Truncate(s.size)
		_, _ = s.f.Seek(s.size, io.SeekStart)
		return "", err
	}
	s.nextSeq++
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
	before := s.check.Seq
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
	if s.check.Seq == before {
		return nil // nothing new is contiguous yet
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
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	return syncDir(s.dir)
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// writeFileSync writes data to path and syncs it before it returns.
func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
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
// It also returns frames committed out of order, as the checkpoint has not
// passed them yet; the store ignores an observation ID it already has.
func (s *Spool) Replay(_ context.Context) ([]domain.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []domain.Observation
	for off := int64(0); ; {
		_, seq, frame, err := readFrame(f, off, s.size)
		if err == io.EOF || errors.Is(err, errTorn) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("spool corrupt magic at %d", off)
		}
		var obs domain.Observation
		if err := json.Unmarshal(framePayload(frame), &obs); err != nil {
			return out, err
		}
		if seq > s.check.Seq {
			out = append(out, obs)
		}
		off += int64(len(frame))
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

// Reclaim drops the frames at or below the contiguous checkpoint. It writes
// the frames it keeps to a new file, syncs it, and renames it over the log.
// It rewrites the whole tail, which suits small logs; a large log would need segments.
func (s *Spool) Reclaim(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.check.Seq == 0 || s.f == nil {
		return nil
	}
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	var keep []byte
	for off := int64(0); ; {
		_, seq, frame, err := readFrame(f, off, s.size)
		if err != nil {
			break // io.EOF; Open already cut any bad tail
		}
		if seq > s.check.Seq {
			keep = append(keep, frame...)
		}
		off += int64(len(frame))
	}
	tmp := s.path + ".rewr"
	if err := writeFileSync(tmp, keep); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err // the old log stays open and in use
	}
	_ = syncDir(s.dir)
	old := s.f
	nf, err := os.OpenFile(s.path, os.O_RDWR, 0o640)
	if err != nil {
		// Writes to the old file would be lost: stop accepting.
		_ = old.Close()
		s.f = nil
		s.degraded = true
		return err
	}
	_ = old.Close()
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
