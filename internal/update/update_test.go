package update

import "testing"

func TestNewerVersion(t *testing.T) {
	if !newerVersion("0.5.0", "0.4.0-m4") {
		t.Fatal("0.5 should be newer")
	}
	if newerVersion("0.1.0", "0.4.0-m4") {
		t.Fatal("older must not count as update")
	}
	if newerVersion("0.4.0", "0.4.0-m4") {
		t.Fatal("same base must not count as update")
	}
}
