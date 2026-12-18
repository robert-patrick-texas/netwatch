//go:build linux

package auth

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// PeerCredUID returns the connecting process UID for a Unix conn, or error.
func PeerCredUID(c net.Conn) (uint32, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("not a unix conn")
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var opErr error
	err = rc.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			opErr = err
			return
		}
		uid = uint32(cred.Uid)
	})
	if err != nil {
		return 0, err
	}
	return uid, opErr
}

// SameUser reports whether peer UID matches the daemon's euid.
func SameUser(c net.Conn) bool {
	uid, err := PeerCredUID(c)
	if err != nil {
		return false
	}
	return uid == uint32(os.Geteuid())
}
