//go:build windows

package testbrowser

import (
	"os"

	"golang.org/x/sys/windows"
)

// tryLockFile takes an exclusive, non-blocking lock on the whole file. The
// lock belongs to this handle and ends when the handle (or the process) does.
func tryLockFile(f *os.File) bool {
	var ol windows.Overlapped
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	return err == nil
}

func unlockFile(f *os.File) {
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}
