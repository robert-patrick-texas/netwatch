package tlsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureSelfSignedLoad(t *testing.T) {
	dir := t.TempDir()
	cert, key, err := EnsureSelfSigned(dir, "test.local")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cert); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerTLS(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Certificates) != 1 {
		t.Fatalf("certs %d", len(cfg.Certificates))
	}
	// Idempotent
	cert2, key2, err := EnsureSelfSigned(dir, "test.local")
	if err != nil || cert2 != cert || key2 != key {
		t.Fatalf("reuse: %v %s %s", err, cert2, key2)
	}
	_ = filepath.Base(cert)
}
