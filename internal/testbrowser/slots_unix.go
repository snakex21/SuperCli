//go:build !windows

package testbrowser

import (
	"os"
	"syscall"
)

// tryLockFile takes an exclusive, non-blocking flock; the kernel drops it
// when the descriptor (or the process) closes.
func tryLockFile(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func unlockFile(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
