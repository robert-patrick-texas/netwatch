package spool

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	// Rejected counts the results that SetAside took out of the log.
	Rejected uint64 `json:"rejected,omitempty"`
}

// Options configures Open.
type Options struct {
	Capacity  int64
	SyncEvery time.Duration
}

// Waiting names a result that is in the log and not committed.
type Waiting struct {
	Seq     uint64
	ID      domain.ObservationID
	Monitor domain.MonitorID
}

// frame is the place of a record above the checkpoint. The offsets count from
// the start of the log before the first Reclaim; Spool.dropped maps them to the file.
type frame struct {
	Waiting
	off, end int64
}

// backlog describes the waiting frames of one monitor.
type backlog struct {
	count  int
	newest uint64 // the sequence number of its last frame
}

// Spool is a framed append-only observation log with capacity, CRC, and contiguous checkpoints.
type Spool struct {
	dir       string
	capacity  int64
	mu        sync.Mutex
	f         *os.File
	running   *os.File // the lock, and the mark of a run that has not ended
	marked    bool     // MarkRunning was called
	path      string
	size      int64
	syncEvery time.Duration
	nextSeq   uint64
	check     CheckpointMeta
	// checkMoved means that checkpoint.json is behind check.
	checkMoved bool
	// dropped counts the bytes that Reclaim took from the start of the log.
	// Every frame that ends at or before stored is committed.
	dropped, stored int64
	waiting         map[domain.ObservationID]frame
	perMonitor      map[domain.MonitorID]backlog
	// committed holds the frames that are committed while an older one waits.
	committed map[uint64]frame

	writeFailed, syncFailed bool // the last write, the last sync
	full                    bool
	gap                     bool
	// truncated counts the bytes the last open cut from a bad tail.
	truncated int64
	// unclean and lastWrite describe the run before this one.
	unclean   bool
	lastWrite time.Time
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
	s := &Spool{
		dir: dir, capacity: capBytes, path: filepath.Join(dir, "observations.log"),
		syncEvery:  syncEvery,
		waiting:    make(map[domain.ObservationID]frame),
		perMonitor: make(map[domain.MonitorID]backlog),
		committed:  make(map[uint64]frame),
		stopSync:   make(chan struct{}),
	}
	var err error
	if s.running, err = os.OpenFile(filepath.Join(dir, "running"), os.O_CREATE|os.O_RDWR, 0o640); err != nil {
		return nil, err
	}
	// Two daemons on one log would each cut the other's last write as a torn tail.
	if err := lockFile(s.running); err != nil {
		_ = s.running.Close()
		return nil, fmt.Errorf("spool %s is in use by another daemon: %w", dir, err)
	}
	if err := s.open(); err != nil {
		_ = s.f.Close()
		_ = s.running.Close()
		return nil, err
	}
	s.syncWG.Add(1)
	go s.syncLoop()
	return s, nil
}

// open reads the log, and the mark of the run before this one.
func (s *Spool) open() error {
	var err error
	if s.f, err = os.OpenFile(s.path, os.O_CREATE|os.O_RDWR, 0o640); err != nil {
		return err
	}
	fi, err := s.f.Stat()
	if err != nil {
		return err
	}
	mark, err := s.running.Stat()
	if err != nil {
		return err
	}
	s.unclean, s.lastWrite = mark.Size() > 0, fi.ModTime()
	return s.recoverOnOpen(fi.Size())
}

// MarkRunning leaves a mark that Close removes, so that the next Open can see a
// run that ended without Close. A start that failed never ran, and leaves the
// mark of the run before it. An error means that the disk took no mark.
func (s *Spool) MarkRunning() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marked = true
	_, err := s.running.WriteAt([]byte("running\n"), 0)
	return err
}

var (
	errBadMagic = errors.New("spool: bad frame magic")
	errTorn     = errors.New("spool: torn frame")
	errClosed   = errors.New("spool closed")
	errFull     = errors.New("spool full")
)

// readFrame reads the whole frame at off; limit is the end of the data.
// It returns io.EOF at limit, errBadMagic when the header does not start with
// the magic, and errTorn when the frame is short, runs past limit, or fails
// its CRC. Any other error is that of the disk, and says nothing about the
// frame. It never allocates more than the data left before limit.
func readFrame(r io.ReaderAt, off, limit int64) (hdr [frameHeaderLen]byte, seq uint64, frame []byte, err error) {
	if off >= limit {
		return hdr, 0, nil, io.EOF
	}
	if limit-off < frameHeaderLen {
		return hdr, 0, nil, errTorn
	}
	if err := readFull(r, hdr[:], off); err != nil {
		return hdr, 0, nil, err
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
	if err := readFull(r, frame, off); err != nil {
		return hdr, 0, nil, err
	}
	body := frame[:frameHeaderLen+plen]
	if crc32.ChecksumIEEE(body) != binary.BigEndian.Uint32(frame[frameHeaderLen+plen:]) {
		return hdr, 0, nil, errTorn
	}
	return hdr, seq, frame, nil
}

// readFull fills b from off. A file that ends too soon has a torn frame.
func readFull(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == io.EOF {
		return errTorn
	}
	return err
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

func (s *Spool) recoverOnOpen(limit int64) error {
	// A missing or unreadable checkpoint counts as 0: every frame replays.
	// Replay is safe to repeat, as the store ignores a known observation ID.
	if b, err := os.ReadFile(filepath.Join(s.dir, "checkpoint.json")); err == nil {
		_ = json.Unmarshal(b, &s.check)
	}
	var lastGood int64
	var maxSeq, firstSeq uint64
	for {
		hdr, seq, b, err := readFrame(s.f, lastGood, limit)
		if err == io.EOF {
			break
		}
		if errors.Is(err, errBadMagic) && lastGood == 0 && !allZero(hdr[:]) {
			// Not a spool at all: refuse, and keep the file for the operator.
			return fmt.Errorf("spool corrupt magic at 0 in %s", s.path)
		}
		if err != nil && !errors.Is(err, errTorn) && !errors.Is(err, errBadMagic) {
			return fmt.Errorf("spool read %s: %w", s.path, err) // do not cut what the disk may give the next time
		}
		if err != nil {
			break // a torn, zero-filled or bad tail: cut below
		}
		var obs domain.Observation
		if err := json.Unmarshal(framePayload(b), &obs); err != nil {
			break
		}
		if firstSeq == 0 {
			firstSeq = seq
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		end := lastGood + int64(len(b))
		if seq > s.check.Seq {
			s.addWaiting(frame{Waiting{seq, obs.ID, obs.MonitorID}, lastGood, end})
		} else {
			s.stored = end
		}
		lastGood = end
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
		s.check.Seq, s.check.ID = firstSeq-1, ""
	}
	// After Reclaim empties the log, maxSeq is 0 but checkpoint may be high —
	// never reuse seqs ≤ checkpoint, or the next open will skip new records.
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

func (s *Spool) addWaiting(fr frame) {
	s.waiting[fr.ID] = fr
	s.perMonitor[fr.Monitor] = backlog{s.perMonitor[fr.Monitor].count + 1, fr.Seq}
}

// Unclean reports whether the daemon before this one ended without Close, and
// when it last wrote to the log.
func (s *Spool) Unclean() (lastWrite time.Time, unclean bool) {
	return s.lastWrite, s.unclean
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
	err := s.syncLocked()
	if s.marked {
		err = errors.Join(err, s.running.Truncate(0))
	}
	err = errors.Join(err, s.f.Close(), s.running.Close())
	s.f = nil
	return err
}

// Accept appends an observation, which has its ID. Unsynced tail may be at risk until Sync.
func (s *Spool) Accept(_ context.Context, obs domain.Observation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return errClosed
	}
	payload, err := json.Marshal(obs)
	if err != nil {
		return err
	}
	need := int64(frameHeaderLen + len(payload) + frameCRCLen)
	usable := s.usableCapacity()
	// Make room when at least half of the log is stored: then the copy of the
	// rest costs no more than it frees, however often this runs.
	var noRoom error
	if free := s.stored - s.dropped; s.size+need > usable && free > 0 && free >= s.size/2 {
		noRoom = s.reclaimLocked()
	}
	if s.size+need > usable {
		s.full = true
		s.gap = true
		return errors.Join(errFull, noRoom)
	}
	seq := s.nextSeq
	var hdr [frameHeaderLen]byte
	copy(hdr[0:4], magic)
	binary.BigEndian.PutUint64(hdr[4:12], seq)
	binary.BigEndian.PutUint32(hdr[12:16], uint32(len(payload)))
	crcIn := append(append([]byte{}, hdr[:]...), payload...)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(crcIn))

	b := make([]byte, 0, need)
	b = append(b, hdr[:]...)
	b = append(b, payload...)
	b = append(b, crcBuf[:]...)
	if _, err := s.f.Write(b); err != nil {
		s.writeFailed = true
		// Cut a partial frame, so later frames do not sit behind a torn one.
		// The seq is not used, so the checkpoint can still advance past it.
		_ = s.f.Truncate(s.size)
		_, _ = s.f.Seek(s.size, io.SeekStart)
		return err
	}
	s.nextSeq++
	off := s.dropped + s.size
	s.addWaiting(frame{Waiting{seq, obs.ID, obs.MonitorID}, off, off + need})
	s.size += need
	s.full, s.writeFailed = false, false
	return nil
}

// Commit marks a result as stored in the database. The checkpoint moves up to
// the oldest result that still waits; the next Sync writes it to disk. After a
// crash before that Sync, the results come back, and the store must ignore them.
func (s *Spool) Commit(id domain.ObservationID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fr, ok := s.waiting[id]
	if !ok {
		return // idempotent
	}
	delete(s.waiting, id)
	if b := s.perMonitor[fr.Monitor]; b.count > 1 {
		s.perMonitor[fr.Monitor] = backlog{b.count - 1, b.newest}
	} else {
		delete(s.perMonitor, fr.Monitor)
	}
	s.committed[fr.Seq] = fr
	for {
		next, ok := s.committed[s.check.Seq+1]
		if !ok {
			return
		}
		delete(s.committed, next.Seq)
		s.check.Seq, s.check.ID = next.Seq, next.ID
		s.stored = next.end
		s.checkMoved = true
	}
}

func (s *Spool) writeCheckpointLocked() error {
	b, err := json.Marshal(s.check)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "checkpoint.json.tmp")
	final := filepath.Join(s.dir, "checkpoint.json")
	if err := writeFileSync(tmp, b); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	if err := syncDir(s.dir); err != nil {
		return err
	}
	s.checkMoved = false
	return nil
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

// Degraded reports that the last write or sync failed, or that results were
// refused and no room came back yet.
func (s *Spool) Degraded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gap || s.writeFailed || s.syncFailed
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

// Waiting lists the results that are not committed, oldest first.
func (s *Spool) Waiting() []Waiting {
	s.mu.Lock()
	out := make([]Waiting, 0, len(s.waiting))
	for _, fr := range s.waiting {
		out = append(out, fr.Waiting)
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b Waiting) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}

// Pending counts the results that are not committed.
func (s *Spool) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.waiting)
}

// Holds reports whether a result of this monitor waits.
func (s *Spool) Holds(id domain.MonitorID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.perMonitor[id].count > 0
}

// OthersWait reports whether any other result of the monitor waits than this one.
func (s *Spool) OthersWait(id domain.ObservationID, m domain.MonitorID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.perMonitor[m].count
	if _, ok := s.waiting[id]; ok {
		n--
	}
	return n > 0
}

// Newest reports whether no newer result of the same monitor waits behind this one.
func (s *Spool) Newest(id domain.ObservationID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	fr, ok := s.waiting[id]
	return !ok || s.perMonitor[fr.Monitor].newest == fr.Seq
}

// Read reads one waiting result from the log. It reports false when the result
// is committed by now.
func (s *Spool) Read(id domain.ObservationID) (domain.Observation, bool, error) {
	var obs domain.Observation
	s.mu.Lock()
	defer s.mu.Unlock()
	fr, ok := s.waiting[id]
	if !ok {
		return obs, false, nil
	}
	if s.f == nil {
		return obs, false, errClosed
	}
	_, _, b, err := readFrame(s.f, fr.off-s.dropped, s.size)
	if err == nil {
		err = json.Unmarshal(framePayload(b), &obs)
	}
	if err != nil {
		return obs, false, fmt.Errorf("spool record %d: %w", fr.Seq, err)
	}
	return obs, true, nil
}

// Sync makes the log durable, then the checkpoint.
func (s *Spool) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	return s.syncLocked()
}

func (s *Spool) syncLocked() error {
	err := s.f.Sync()
	if err == nil && s.checkMoved {
		err = s.writeCheckpointLocked()
	}
	s.syncFailed = err != nil
	return err
}

// Reclaim drops the frames at or below the contiguous checkpoint. It copies
// the rest to a new file, syncs it, and renames it over the log.
func (s *Spool) Reclaim(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	return s.reclaimLocked()
}

func (s *Spool) reclaimLocked() error {
	free := s.stored - s.dropped
	if free > 0 {
		tmp := s.path + ".rewr"
		nf, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o640)
		if err != nil {
			return err
		}
		_, err = io.Copy(nf, io.NewSectionReader(s.f, free, s.size-free))
		if err == nil {
			err = nf.Sync()
		}
		if err == nil {
			err = os.Rename(tmp, s.path)
		}
		if err != nil {
			_ = nf.Close()
			_ = os.Remove(tmp) // half a copy must not keep a full disk full
			return err         // the old log stays open and in use
		}
		_ = syncDir(s.dir)
		_ = s.f.Close()
		s.f = nf // its offset is at the end of the copy
		s.size -= free
		s.dropped = s.stored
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
