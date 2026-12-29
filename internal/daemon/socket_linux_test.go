package daemon

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestSocketHasItsModeFromTheStart watches the directory: no process may see
// the socket at its path before its mode is right.
func TestSocketHasItsModeFromTheStart(t *testing.T) {
	dir := t.TempDir()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Skipf("no inotify: %v", err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_CREATE|syscall.IN_ATTRIB|syscall.IN_MOVED_TO); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "n.sock")
	ln, err := listenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if fi, err := os.Lstat(path); err != nil || fi.Mode() != os.ModeSocket|0o660 {
		t.Fatalf("socket: %v %v, want mode 0660", fi, err)
	}

	buf := make([]byte, 4096)
	n, err := syscall.Read(fd, buf)
	if err != nil {
		t.Fatal(err)
	}
	var seen []uint32
	for ev := buf[:n]; len(ev) >= syscall.SizeofInotifyEvent; {
		mask, size := binary.NativeEndian.Uint32(ev[4:]), binary.NativeEndian.Uint32(ev[12:])
		name := ev[syscall.SizeofInotifyEvent:][:size]
		if string(bytes.TrimRight(name, "\x00")) == "n.sock" {
			seen = append(seen, mask)
		}
		ev = ev[syscall.SizeofInotifyEvent+int(size):]
	}
	if len(seen) != 1 || seen[0] != syscall.IN_MOVED_TO {
		t.Fatalf("events of the socket = %#x, want one move into place and no change of its mode", seen)
	}
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 1 {
		t.Fatalf("left in the directory: %v %v, want the socket only", left, err)
	}
}

// TestLongestSocketPathWorks uses the longest path that Linux takes for a
// socket. The path that the socket has first must not be longer.
func TestLongestSocketPathWorks(t *testing.T) {
	const longest = 107
	base, err := os.MkdirTemp("", "nw") // short, unlike t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	pad := longest - len(base) - len("//netwatch.sock")
	if pad < 1 {
		t.Skipf("the temporary directory %s is too long for this test", base)
	}
	dir := filepath.Join(base, strings.Repeat("d", pad))
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for range 20 { // the name of the first path has a random length
		ln, err := listenUnix(filepath.Join(dir, "netwatch.sock"))
		if err != nil {
			t.Fatal(err)
		}
		_ = ln.Close()
	}
}
