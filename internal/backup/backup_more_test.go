package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/store"
)

func writeFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tgz builds an archive from name/content pairs.
func tgz(t *testing.T, files ...string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i := 0; i+1 < len(files); i += 2 {
		if err := tw.WriteHeader(&tar.Header{Name: files[i], Mode: 0o640, Size: int64(len(files[i+1])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "a.tgz")
	writeFile(t, p, buf.String(), 0o600)
	return p
}

func dirtyDataDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	writeFile(t, filepath.Join(d, "netwatch.db"), "old", 0o640)
	writeFile(t, filepath.Join(d, "spool", "observations.log"), "old spool", 0o640)
	return d
}

func assertUntouched(t *testing.T, d string) {
	t.Helper()
	if got := readFile(t, filepath.Join(d, "netwatch.db")); got != "old" {
		t.Errorf("netwatch.db = %q, want it untouched", got)
	}
	if got := readFile(t, filepath.Join(d, "spool", "observations.log")); got != "old spool" {
		t.Errorf("spool = %q, want it untouched", got)
	}
}

func TestRestoreForceChecksTheArchiveFirst(t *testing.T) {
	good := tgz(t, "BACKUP.txt", marker, "netwatch.db", "new")
	raw, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	damaged := filepath.Join(t.TempDir(), "damaged.tgz")
	writeFile(t, damaged, string(raw[:len(raw)/2]), 0o600)
	notGzip := filepath.Join(t.TempDir(), "plain.txt")
	writeFile(t, notGzip, "hello", 0o600)
	foreign := tgz(t, "netwatch.db", "new") // no BACKUP.txt

	for name, archive := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "missing.tgz"),
		"damaged": damaged,
		"notGzip": notGzip,
		"foreign": foreign,
	} {
		d := dirtyDataDir(t)
		if err := Restore(archive, d, true); err == nil {
			t.Errorf("%s: Restore succeeded, want an error", name)
		}
		assertUntouched(t, d)
	}
}

func TestRestoreKeepsEntriesInsideDataDir(t *testing.T) {
	parent := t.TempDir()
	d := filepath.Join(parent, "data")
	archive := tgz(t, "BACKUP.txt", marker, "../../escape.txt", "x", "/abs.txt", "y")
	if err := Restore(archive, d, false); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(d, "escape.txt")); got != "x" {
		t.Errorf("escape.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(d, "abs.txt")); got != "y" {
		t.Errorf("abs.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(parent, "escape.txt")); !os.IsNotExist(err) {
		t.Errorf("an entry landed outside the data directory: %v", err)
	}
}

func TestRestoreRefusesNonEmptyWithoutForce(t *testing.T) {
	d := dirtyDataDir(t)
	if err := Restore(tgz(t, "BACKUP.txt", marker, "netwatch.db", "new"), d, false); err == nil {
		t.Fatal("Restore into a non-empty directory without force: want an error")
	}
	assertUntouched(t, d)
}

func listenDaemon(t *testing.T, dir string) net.Listener {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(dir, "netwatch.sock"))
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	return l
}

func TestRefusesWhileDaemonRuns(t *testing.T) {
	d := dirtyDataDir(t)
	l := listenDaemon(t, d)
	defer l.Close()
	out := filepath.Join(t.TempDir(), "b.tgz")
	if err := Create(d, out); !errors.Is(err, ErrDaemonRunning) {
		t.Errorf("Create err = %v, want ErrDaemonRunning", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("Create wrote %s while refusing", out)
	}
	if err := Restore(tgz(t, "BACKUP.txt", marker, "netwatch.db", "new"), d, true); !errors.Is(err, ErrDaemonRunning) {
		t.Errorf("Restore err = %v, want ErrDaemonRunning", err)
	}
	assertUntouched(t, d)
}

func TestStaleSocketDoesNotBlock(t *testing.T) {
	d := dirtyDataDir(t)
	l := listenDaemon(t, d)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close() // the socket file stays, with no daemon behind it
	if _, err := os.Stat(filepath.Join(d, "netwatch.sock")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "b.tgz")
	if err := Create(d, out); err != nil {
		t.Fatalf("Create with a stale socket: %v", err)
	}
	r := filepath.Join(t.TempDir(), "r")
	if err := Restore(out, r, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r, "netwatch.sock")); !os.IsNotExist(err) {
		t.Error("the socket was archived")
	}
}

func TestCreateInsideDataDirSkipsItself(t *testing.T) {
	d := dirtyDataDir(t)
	out := filepath.Join(d, "backups", "b.tgz")
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := Create(d, out); err != nil {
		t.Fatal(err)
	}
	r := filepath.Join(t.TempDir(), "r")
	if err := Restore(out, r, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"backups/b.tgz", "backups/b.tgz.tmp"} {
		if _, err := os.Stat(filepath.Join(r, name)); !os.IsNotExist(err) {
			t.Errorf("%s is in its own archive", name)
		}
	}
	if got := readFile(t, filepath.Join(r, "netwatch.db")); got != "old" {
		t.Errorf("netwatch.db = %q", got)
	}
}

func TestCreateFailureKeepsThePreviousArchive(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	d := dirtyDataDir(t)
	writeFile(t, filepath.Join(d, "secret"), "x", 0o000)
	out := filepath.Join(t.TempDir(), "b.tgz")
	writeFile(t, out, "previous", 0o600)
	if err := Create(d, out); err == nil {
		t.Fatal("Create with an unreadable file: want an error")
	}
	if got := readFile(t, out); got != "previous" {
		t.Errorf("the previous archive was overwritten: %q", got)
	}
	if err := Create(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "c.tgz")); err == nil {
		t.Error("Create of a missing data directory: want an error")
	}
}

func TestSQLiteRoundTrip(t *testing.T) {
	src := t.TempDir()
	ctx := context.Background()
	s, err := store.OpenSQLite(filepath.Join(src, "netwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := s.UpsertMonitor(ctx, domain.Monitor{ID: "m1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyObservation(ctx, domain.Observation{ID: "o1", MonitorID: "m1", FinishedAt: now, Outcome: domain.OutcomeOK, Sent: 1, OK: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(src, "tls", "key.pem"), "key", 0o600)
	if err := os.MkdirAll(filepath.Join(src, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "b.tgz")
	if err := Create(src, out); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "restore")
	if err := Restore(out, dst, false); err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenSQLite(filepath.Join(dst, "netwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	list, err := r.ListObservations(ctx, "m1", 10)
	if err != nil || len(list) != 1 || list[0].ID != "o1" || !list[0].FinishedAt.Equal(now) {
		t.Fatalf("restored observations = %+v, err = %v", list, err)
	}
	fi, err := os.Stat(filepath.Join(dst, "tls", "key.pem"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key.pem: %v, mode %v", err, fi.Mode().Perm())
	}
	if fi, err := os.Stat(filepath.Join(dst, "acme")); err != nil || !fi.IsDir() {
		t.Errorf("empty acme directory not restored: %v", err)
	}
}
