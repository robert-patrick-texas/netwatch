//go:build !linux

package spool

import "os"

// lockFile does nothing on this platform.
func lockFile(*os.File) error { return nil }
