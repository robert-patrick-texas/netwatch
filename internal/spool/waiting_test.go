package spool

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"netwatch/internal/domain"
)

// crash returns a copy of the spool as a killed daemon leaves it: with no Close.
func crash(t *testing.T, dir string) string {
	t.Helper()
	to := t.TempDir()
	if err := os.CopyFS(to, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	return to
}

func rejectedLines(t *testing.T, path string) []rejection {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []rejection
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var r rejection
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, r)
	}
	return out
}

func waitingObs(t *testing.T, s *Spool, id string) domain.Observation {
	t.Helper()
	obs, ok, err := s.Read(domain.ObservationID(id))
	if err != nil || !ok {
		t.Fatalf("read %s: ok=%v err=%v", id, ok, err)
	}
	return obs
}

func TestSetAsideFreesTheCheckpointAndKeepsTheRecord(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "bad")
	accept(t, s, "good")
	commit(t, s, "good")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.SetAside(waitingObs(t, s, "bad"), errors.New("value too long"), at); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAside(domain.Observation{ID: "bad"}, errors.New("again"), at); err != nil {
		t.Fatal(err)
	}
	if cp := s.Checkpoint(); cp.Seq != 2 || cp.Rejected != 1 {
		t.Fatalf("checkpoint = %+v, want seq 2 and one rejected", cp)
	}
	got := rejectedLines(t, filepath.Join(dir, rejectedName))
	if len(got) != 1 || !got[0].At.Equal(at) || got[0].Error != "value too long" ||
		got[0].Observation.ID != "bad" || got[0].Observation.Outcome != domain.OutcomeOK {
		t.Fatalf("rejected = %+v", got)
	}
	if err := s.Reclaim(bg); err != nil || s.Size() != 0 {
		t.Fatalf("size after reclaim = %d, err %v", s.Size(), err)
	}
	// The count and the checkpoint are on disk at once: also a killed daemon keeps them.
	s2 := openT(t, crash(t, dir), 1<<20)
	if cp := s2.Checkpoint(); cp.Rejected != 1 || s2.Pending() != 0 {
		t.Fatalf("after a crash: checkpoint %+v, %d waiting", cp, s2.Pending())
	}
}

func TestSetAsideKeepsTheResultWhenTheFileCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "bad")
	if err := os.Mkdir(filepath.Join(dir, rejectedName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAside(waitingObs(t, s, "bad"), errors.New("no"), time.Now()); err == nil {
		t.Fatal("want an error")
	}
	if s.Pending() != 1 || s.Checkpoint().Rejected != 0 {
		t.Fatalf("the result left the spool: %d waiting, %+v", s.Pending(), s.Checkpoint())
	}
}

func TestRejectedFileIsCapped(t *testing.T) {
	old := rejectedCap
	t.Cleanup(func() { rejectedCap = old })
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		accept(t, s, id)
		if err := s.SetAside(waitingObs(t, s, id), errors.New("no"), time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(filepath.Join(dir, rejectedName)); err != nil {
			t.Fatal(err)
		} else if i == 0 {
			rejectedCap = 2 * fi.Size() // two lines
		}
	}
	ids := func(name string) (out []string) {
		for _, r := range rejectedLines(t, filepath.Join(dir, name)) {
			out = append(out, string(r.Observation.ID))
		}
		return out
	}
	if cur, prev := ids(rejectedName), ids(rejectedOldName); !reflect.DeepEqual(cur, []string{"e"}) || !reflect.DeepEqual(prev, []string{"c", "d"}) {
		t.Fatalf("files hold %v and %v; want [e] and [c d]", cur, prev)
	}
	if s.Checkpoint().Rejected != 5 {
		t.Fatalf("count = %d, want 5: it does not depend on the files", s.Checkpoint().Rejected)
	}
}

func TestRejectedLineAfterHalfALineIsReadable(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "bad")
	path := filepath.Join(dir, rejectedName)
	if err := os.WriteFile(path, []byte(`{"at":"2026-`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAside(waitingObs(t, s, "bad"), errors.New("no"), time.Now()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var r rejection
	if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &r) != nil || r.Observation.ID != "bad" {
		t.Fatalf("file = %q", b)
	}
}

func TestUncleanStopIsSeenOnce(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	if _, unclean := s.Unclean(); unclean {
		t.Fatal("a new spool is not an unclean stop")
	}
	if err := s.MarkRunning(); err != nil {
		t.Fatal(err)
	}
	accept(t, s, "a")
	killed := crash(t, dir)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(logPath(killed), at, at); err != nil {
		t.Fatal(err)
	}
	s2 := openT(t, killed, 1<<20)
	last, unclean := s2.Unclean()
	if !unclean || !last.Equal(at) {
		t.Fatalf("after a kill: unclean=%v last write %v, want %v", unclean, last, at)
	}
	if err := s2.Close(); err != nil { // a start that failed
		t.Fatal(err)
	}
	s3 := openT(t, killed, 1<<20)
	if _, unclean := s3.Unclean(); !unclean {
		t.Fatal("a start that failed hides the unclean stop before it")
	}
	if err := errors.Join(s3.MarkRunning(), s3.Close()); err != nil {
		t.Fatal(err)
	}
	if _, unclean := openT(t, killed, 1<<20).Unclean(); unclean {
		t.Fatal("a clean stop is reported as unclean")
	}
}

func TestSecondDaemonOnTheSameSpoolIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	appendBytes(t, dir, []byte("NWSP")) // the first bytes of a write in progress
	if s2, err := Open(dir, nil); err == nil {
		_ = s2.Close()
		t.Fatal("a second Open took the spool of a running daemon")
	}
	if fi, err := os.Stat(logPath(dir)); err != nil || fi.Size() != s.Size()+4 {
		t.Fatalf("the refused Open changed the log: %v %v", fi, err)
	}
}

// TestCommitReachesTheDiskWithTheNextSync checks that a crash before the sync
// gives the results again, and that one after it does not.
func TestCommitReachesTheDiskWithTheNextSync(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	commit(t, s, "a")
	if got := replayIDs(t, openT(t, crash(t, dir), 1<<20)); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("before the sync: %v, want [a]", got)
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := replayIDs(t, openT(t, crash(t, dir), 1<<20)); len(got) != 0 {
		t.Fatalf("after the sync: %v, want none", got)
	}
}

func TestReadFollowsTheReclaims(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	for _, id := range []string{"a", "b", "c", "d"} {
		accept(t, s, id)
	}
	for _, id := range []string{"a", "b"} { // one Reclaim after each
		commit(t, s, id)
		if err := s.Reclaim(bg); err != nil {
			t.Fatal(err)
		}
		accept(t, s, id+"2")
	}
	want := []string{"c", "d", "a2", "b2"}
	if got := replayIDs(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("replay = %v, want %v", got, want)
	}
	if got := replayIDs(t, openT(t, crash(t, dir), 1<<20)); !reflect.DeepEqual(got, want) {
		t.Fatalf("replay after a crash = %v, want %v", got, want)
	}
}

// TestFullSpoolMakesRoomByItself fills the spool with stored results. The next
// one must fit, and not wait for the hourly Reclaim.
func TestFullSpoolMakesRoomByItself(t *testing.T) {
	s := openT(t, t.TempDir(), 2048)
	for i := range 50 {
		id := "id" + string(rune('A'+i))
		accept(t, s, id)
		commit(t, s, id)
	}
	if s.Full() || s.GapExposed() || s.Degraded() || s.Checkpoint().Seq != 50 {
		t.Fatalf("full=%v gap=%v degraded=%v checkpoint=%+v", s.Full(), s.GapExposed(), s.Degraded(), s.Checkpoint())
	}
}

func TestDegradedFollowsTheLastSync(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	commit(t, s, "a")
	tmp := filepath.Join(dir, "checkpoint.json.tmp")
	if err := os.Mkdir(tmp, 0o750); err != nil { // the checkpoint cannot be written now
		t.Fatal(err)
	}
	if err := s.Sync(); err == nil || !s.Degraded() {
		t.Fatalf("err=%v degraded=%v, want both", err, s.Degraded())
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(); err != nil || s.Degraded() {
		t.Fatalf("err=%v degraded=%v after a sync that worked", err, s.Degraded())
	}
}

func TestBacklogOfAMonitor(t *testing.T) {
	s := openT(t, t.TempDir(), 1<<20)
	accept(t, s, "a")
	accept(t, s, "b") // both of monitor m
	if !s.Holds("m") || s.Holds("other") || s.Newest("a") || !s.Newest("b") || s.Pending() != 2 {
		t.Fatalf("holds=%v newest a=%v b=%v pending=%d", s.Holds("m"), s.Newest("a"), s.Newest("b"), s.Pending())
	}
	commit(t, s, "a", "b")
	if s.Holds("m") || s.Pending() != 0 {
		t.Fatal("nothing waits after the commits")
	}
}

// TestDiskErrorAtOpenCutsNothing gives Open a log that it cannot read. A cut
// there would lose good results.
func TestDiskErrorAtOpenCutsNothing(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	size := s.Size()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	unreadable, err := os.OpenFile(logPath(dir), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unreadable.Close()
	broken := &Spool{dir: dir, path: logPath(dir), f: unreadable}
	if err := broken.recoverOnOpen(size); err == nil {
		t.Fatal("want the error of the disk")
	}
	if fi, err := os.Stat(logPath(dir)); err != nil || fi.Size() != size {
		t.Fatalf("the log was cut: %v %v, want %d bytes", fi, err, size)
	}
}

// TestFailedReclaimIsNotSilent fills a log that is mostly stored, on a disk with
// no room for the copy. The result is lost, so health must say so.
func TestFailedReclaimIsNotSilent(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 2048)
	tmp := logPath(dir) + ".rewr"
	if err := os.Mkdir(tmp, 0o750); err != nil {
		t.Fatal(err)
	}
	fill := func() (err error) {
		for i := 0; i < 50 && err == nil; i++ {
			id := domain.ObservationID(domain.NewID())
			_, err = s.Accept(bg, domain.Observation{ID: id, MonitorID: "m"})
			s.Commit(id)
		}
		return err
	}
	if err := fill(); err == nil || !s.Full() || !s.Degraded() {
		t.Fatalf("err=%v full=%v degraded=%v, want all three", err, s.Full(), s.Degraded())
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := fill(); err != nil || s.Full() || s.Degraded() {
		t.Fatalf("with room again: err=%v full=%v degraded=%v", err, s.Full(), s.Degraded())
	}
}

// TestFailedReclaimLeavesNoCopy fails in the middle of the copy, as on a full
// disk. The rest of the copy must not keep the disk full.
func TestFailedReclaimLeavesNoCopy(t *testing.T) {
	dir := t.TempDir()
	s := openT(t, dir, 1<<20)
	accept(t, s, "a")
	accept(t, s, "b")
	commit(t, s, "a")
	unreadable, err := os.OpenFile(logPath(dir), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unreadable.Close()
	good := s.f
	s.f = unreadable
	err = s.Reclaim(bg)
	s.f = good
	if err == nil {
		t.Fatal("want the error of the copy")
	}
	if _, err := os.Stat(logPath(dir) + ".rewr"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the copy is still there: %v", err)
	}
	if got := replayIDs(t, s); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("waiting = %v, want [b]", got)
	}
}
