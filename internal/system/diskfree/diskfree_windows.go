//go:build windows

package diskfree

import "golang.org/x/sys/windows"

func free(path string) (int64, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var available, total, totalFree uint64
	if windows.GetDiskFreeSpaceEx(p, &available, &total, &totalFree) != nil {
		return 0, false
	}
	return int64(available), true
}
