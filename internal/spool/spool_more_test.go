package spool

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"netwatch/internal/domain"
)

var bg = context.Background()

func openT(t *testing.T, dir string, capacity int64) *Spool {
	t.Helper()
	s, err := Open(dir, &Options{Capacity: capacity, SyncEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func accept(t *testing.T, s *Spool, id string) {
	t.Helper()
	if _, err := s.Accept(bg, domain.Observation{ID: domain.ObservationID(id), MonitorID: "m", Outcome: domain.OutcomeOK, Sent: 1, OK: 1}); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, s *Spool, ids ...string) {
	t.Helper()
	for _, id := range ids {
		s.Commit(domain.ObservationID(id))
	}
}

func replayIDs(t *testing.T, s *Spool) []string {
	t.Helper()
	list, err := s.replay()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, o := range list {
		out = append(out, string(o.ID))
	}
	return out
}

func logPath(dir string) string { return filepath.Join(dir, "observations.log") }

func appendBytes(t *testing.T, dir string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(logPath(dir), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRefusesForeignFileAndKeepsIt(t *testing.T) {
	dir := t.TempDir()
	junk := bytes.Repeat([]byte("not a spool "), 8)
	if err := os.WriteFile(logPath(dir), junk, 0o640); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(dir, &Options{SyncEvery: time.Hour}); err == nil {
		_ = s.Close()
		t.Fatal("Open accepted a file that is not a spool")
	}
	got, err := os.ReadFile(logPath(dir))
	if err != nil || !bytes.Equal(got, junk) {
		t.Fatalf("Open changed the refused file: %d bytes left, err %v", len(got), err)
	}
}

func TestHugeFrameLengthIsATornTail(t *testing.T) {
	for _, plen := range []uint32{0xFFFFFFFF, 0xFFFFFFFE, 1 << 30} {
		dir := t.TempDir()
		s := openT(t, dir, 1<<20)
		accept(t, s, "a")
		_ = s.Close()
		var hdr [frameHeaderLen]byte
		copy(hdr[:], magic)
		binary.BigEndian.PutUint64(hdr[4:12], 2)
		binary.BigEndian.PutUint32(hdr[12:16], plen)
		appendBytes(t, dir, append(hdr[:], "junk1234"...)) // bytes after the header, as in a real torn write

		s2 := openT(t, dir, 1<<20) // must not panic or allocate plen bytes
		if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"a"}) {
			t.Errorf("plen %#x: replay = %v, want [a]", plen, got)
		}
		if s2.Truncated() != frameHeaderLen+8 {
			t.Errorf("plen %#x: truncated = %d, want %d", plen, s2.Truncated(), frameHeaderLen+8)
		}
	}
}

func TestCRCErrorCutsTheLogAtTheBadFrame(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	one := s.Size()
	accept(t, s, "b")
	accept(t, s, "c")
	full := s.Size()
	_ = s.Close()
	b, err := os.ReadFile(logPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	b[one+frameHeaderLen+2] ^= 0xFF // a payload byte of frame b
	if err := os.WriteFile(logPath(dir), b, 0o640); err != nil {
		t.Fatal(err)
	}
	s2 := openT(t, dir, 1<<20)
	// Frame c is good, but it sits behind the bad frame: the open drops it too.
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("replay = %v, want [a]", got)
	}
	if s2.Truncated() != full-one || s2.Size() != one {
		t.Errorf("truncated = %d, size = %d; want %d and %d", s2.Truncated(), s2.Size(), full-one, one)
	}
	accept(t, s2, "d") // the log takes new frames after the cut
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"a", "d"}) {
		t.Errorf("replay after accept = %v", got)
	}
}

func TestCleanOpenTruncatesNothing(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	_ = s.Close()
	if s2 := openT(t, dir, 1<<20); s2.Truncated() != 0 {
		t.Errorf("truncated = %d on a clean log", s2.Truncated())
	}
}

func TestRestartReplaysOnlyUncommitted(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	accept(t, s, "b")
	accept(t, s, "c")
	commit(t, s, "a")
	_ = s.Close()

	s2 := openT(t, dir, 1<<20)
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Fatalf("replay = %v, want [b c]", got)
	}
	commit(t, s2, "b", "c")
	if s2.Checkpoint().Seq != 3 {
		t.Fatalf("checkpoint = %+v, want seq 3", s2.Checkpoint())
	}
	_ = s2.Close()

	s3 := openT(t, dir, 1<<20)
	if got := replayIDs(t, s3); len(got) != 0 {
		t.Fatalf("replay after all commits = %v", got)
	}
	accept(t, s3, "d")
	commit(t, s3, "d")
	if cp := s3.Checkpoint(); cp.Seq != 4 || cp.ID != "d" {
		t.Errorf("checkpoint = %+v, want seq 4, id d", cp)
	}
}

func TestOutOfOrderCommitReplaysAfterRestart(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	accept(t, s, "b")
	commit(t, s, "b") // held in memory: a is not committed yet
	if _, err := os.Stat(filepath.Join(dir, "checkpoint.json")); !os.IsNotExist(err) {
		t.Errorf("checkpoint file written before the checkpoint moved: %v", err)
	}
	_ = s.Close()
	s2 := openT(t, dir, 1<<20)
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("replay = %v, want [a b]: the store must ignore b the second time", got)
	}
}

func TestCommitUnknownIDIsANoOp(t *testing.T) {
	s := openT(t, t.TempDir(), 1<<20)
	commit(t, s, "nope")
	if s.Checkpoint().Seq != 0 {
		t.Errorf("checkpoint = %+v", s.Checkpoint())
	}
}

func TestFailedWriteLeavesNoSeqGap(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	ro, err := os.Open(logPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	s.mu.Lock()
	good := s.f
	s.f = ro // writes now fail
	s.mu.Unlock()
	if _, err := s.Accept(bg, domain.Observation{ID: "lost", MonitorID: "m"}); err == nil {
		t.Fatal("Accept on a read-only file: want an error")
	}
	if !s.Degraded() || s.Size() != 0 {
		t.Fatalf("degraded = %v, size = %d", s.Degraded(), s.Size())
	}
	s.mu.Lock()
	s.f = good
	s.mu.Unlock()
	accept(t, s, "a")
	if s.Degraded() {
		t.Error("degraded stays set after a write that worked")
	}
	commit(t, s, "a")
	if s.Checkpoint().Seq != 1 {
		t.Fatalf("checkpoint = %+v, want seq 1: a failed write must not use a seq", s.Checkpoint())
	}
}

func TestLostCheckpointAfterReclaimStillAdvances(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	accept(t, s, "b")
	accept(t, s, "c")
	commit(t, s, "a", "b", "c")
	if err := s.Reclaim(bg); err != nil {
		t.Fatal(err)
	}
	accept(t, s, "d")
	accept(t, s, "e")
	_ = s.Close()
	if err := os.Remove(filepath.Join(dir, "checkpoint.json")); err != nil {
		t.Fatal(err)
	}
	s2 := openT(t, dir, 1<<20)
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"d", "e"}) {
		t.Fatalf("replay = %v, want [d e]", got)
	}
	commit(t, s2, "d", "e")
	if s2.Checkpoint().Seq != 5 {
		t.Fatalf("checkpoint = %+v, want seq 5", s2.Checkpoint())
	}
	if err := s2.Reclaim(bg); err != nil {
		t.Fatal(err)
	}
	if s2.Size() != 0 {
		t.Errorf("size after reclaim = %d, want 0", s2.Size())
	}
}

func TestCorruptCheckpointReplaysEverything(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	accept(t, s, "b")
	commit(t, s, "a")
	_ = s.Close()
	if err := os.WriteFile(filepath.Join(dir, "checkpoint.json"), []byte("{bad"), 0o640); err != nil {
		t.Fatal(err)
	}
	s2 := openT(t, dir, 1<<20)
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("replay = %v, want [a b]", got)
	}
}

func TestReclaimKeepsUncommittedAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	accept(t, s, "b")
	one := s.Size()
	accept(t, s, "c")
	commit(t, s, "a", "b")
	before := s.Size()
	if err := s.Reclaim(bg); err != nil {
		t.Fatal(err)
	}
	if s.Size() != before-one {
		t.Errorf("size after reclaim = %d, want %d", s.Size(), before-one)
	}
	if got := replayIDs(t, s); !reflect.DeepEqual(got, []string{"c"}) {
		t.Errorf("replay = %v, want [c]", got)
	}
	accept(t, s, "d") // appends to the new file
	_ = s.Close()
	s2 := openT(t, dir, 1<<20)
	if got := replayIDs(t, s2); !reflect.DeepEqual(got, []string{"c", "d"}) {
		t.Fatalf("replay after restart = %v, want [c d]", got)
	}
	commit(t, s2, "c", "d")
	if s2.Checkpoint().Seq != 4 {
		t.Errorf("checkpoint = %+v, want seq 4", s2.Checkpoint())
	}
}

func TestFullThenReclaimResumes(t *testing.T) {
	s := openT(t, t.TempDir(), 2048)
	msg := string(bytes.Repeat([]byte("x"), 300))
	var ids []string
	for i := 0; ; i++ {
		id := string(rune('a' + i))
		if _, err := s.Accept(bg, domain.Observation{ID: domain.ObservationID(id), MonitorID: "m", Message: msg}); err != nil {
			break
		}
		ids = append(ids, id)
		if i > 20 {
			t.Fatal("capacity never reached")
		}
	}
	if !s.Full() || !s.GapExposed() || !s.Degraded() {
		t.Fatalf("full = %v, gap = %v, degraded = %v", s.Full(), s.GapExposed(), s.Degraded())
	}
	commit(t, s, ids...)
	if err := s.Reclaim(bg); err != nil {
		t.Fatal(err)
	}
	if s.Full() || s.GapExposed() {
		t.Errorf("after reclaim: full = %v, gap = %v", s.Full(), s.GapExposed())
	}
	if s.Degraded() {
		t.Error("degraded stays set after the spool has room again")
	}
	accept(t, s, "z")
}

func TestClosedSpool(t *testing.T) {
	s, err := Open(t.TempDir(), nil) // defaults: 4 GiB, sync each second
	if err != nil {
		t.Fatal(err)
	}
	if s.capacity != defaultCap || s.syncEvery != time.Second {
		t.Errorf("defaults: capacity %d, sync %s", s.capacity, s.syncEvery)
	}
	accept(t, s, "a")
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := s.Accept(bg, domain.Observation{ID: "b"}); err == nil {
		t.Error("Accept after Close: want an error")
	}
	if err := s.Sync(); err != nil {
		t.Errorf("Sync after Close: %v", err)
	}
	commit(t, s, "a")
	if err := s.Reclaim(bg); err != nil {
		t.Errorf("Reclaim after Close: %v", err)
	}
}

func TestUsableCapacity(t *testing.T) {
	for _, c := range []struct{ capacity, want int64 }{
		{defaultCap, defaultCap - headroom},
		{1000, 750},
		{100, 36},
		{64, 64},
	} {
		s := &Spool{capacity: c.capacity}
		if got := s.usableCapacity(); got != c.want {
			t.Errorf("capacity %d: usable = %d, want %d", c.capacity, got, c.want)
		}
	}
}
