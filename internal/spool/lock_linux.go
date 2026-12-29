package spool

import (
	"os"
	"syscall"
)

// lockFile takes the lock on f, or fails at once when another process has it.
// The kernel drops the lock when the process ends, however it ends.
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
