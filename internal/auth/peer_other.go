//go:build !linux

package auth

import (
	"fmt"
	"net"
)

// PeerCredUID is not available on this platform.
func PeerCredUID(c net.Conn) (uint32, error) {
	return 0, fmt.Errorf("peer credentials unsupported on this platform")
}

// SameUser is always false when peer creds are unavailable.
func SameUser(c net.Conn) bool { return false }
