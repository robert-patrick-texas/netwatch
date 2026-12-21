package tlsutil

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestSelfSignedKeptAndValid(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	cert, key, err := EnsureSelfSigned(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(cert)
	st, err := os.Stat(key)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v %v", st.Mode(), err)
	}
	block, _ := pem.Decode(first)
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject.CommonName != "netwatch.local" || c.VerifyHostname("localhost") != nil || c.VerifyHostname("127.0.0.1") != nil {
		t.Fatalf("names: %v %v %v", c.Subject.CommonName, c.DNSNames, c.IPAddresses)
	}
	if _, _, err := EnsureSelfSigned(dir, "other.example.com"); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(cert)
	if string(again) != string(first) {
		t.Fatal("an existing pair must be kept across restarts")
	}
	cfg, err := LoadServerTLS(cert, key)
	if err != nil || len(cfg.Certificates) != 1 || cfg.MinVersion == 0 {
		t.Fatalf("%v %v", cfg, err)
	}
}

func TestSelfSignedErrors(t *testing.T) {
	if _, err := LoadServerTLS("/nonexistent/c.pem", "/nonexistent/k.pem"); err == nil {
		t.Fatal("missing files accepted")
	}
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureSelfSigned(filepath.Join(f, "tls"), ""); err == nil {
		t.Fatal("a dir under a file accepted")
	}
}
