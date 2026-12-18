package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBackupRestoreRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "netwatch.db"), []byte("sqlite-bytes"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "tls"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "tls", "cert.pem"), []byte("cert"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(src, "netwatch.sock"), []byte("sock"), 0o660)

	arch := filepath.Join(t.TempDir(), "b.tgz")
	if err := Create(src, arch); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	// force empty by using new dir
	dst2 := filepath.Join(dst, "restore")
	if err := Restore(arch, dst2, false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dst2, "netwatch.db"))
	if err != nil || string(b) != "sqlite-bytes" {
		t.Fatalf("db: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(dst2, "netwatch.sock")); !os.IsNotExist(err) {
		t.Fatal("sock should be skipped")
	}

	// --force must drop stale WAL/spool from a prior data dir.
	dirty := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirty, "netwatch.db"), []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "netwatch.db-wal"), []byte("wal-stale"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirty, "spool"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "spool", "x"), []byte("oldspool"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := Restore(arch, dirty, true); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(filepath.Join(dirty, "netwatch.db"))
	if err != nil || string(b) != "sqlite-bytes" {
		t.Fatalf("forced restore db: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(dirty, "netwatch.db-wal")); !os.IsNotExist(err) {
		t.Fatal("stale wal should be removed")
	}
}
