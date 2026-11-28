//go:build windows

package childproc

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func descendantActivity() (DescendantActivity, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return DescendantActivity{}, false
	}
	defer windows.CloseHandle(snap)
	children := map[uint32][]uint32{}
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		if entry.ProcessID != entry.ParentProcessID {
			children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
		}
	}
	var out DescendantActivity
	seen := map[uint32]bool{}
	queue := append([]uint32(nil), children[uint32(os.Getpid())]...)
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		queue = append(queue, children[pid]...)
		out.Count++
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue
		}
		var creation, exit, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &creation, &exit, &kernel, &user) == nil {
			out.CPU += filetimeDuration(kernel) + filetimeDuration(user)
		}
		windows.CloseHandle(h)
	}
	return out, true
}

func filetimeDuration(ft windows.Filetime) time.Duration {
	return time.Duration((int64(ft.HighDateTime)<<32 | int64(ft.LowDateTime)) * 100)
}
