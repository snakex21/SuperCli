//go:build windows

package childproc

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// treeActivity sums the given processes and their descendants; nil roots
// mean this process's descendants.
func treeActivity(roots []uint32) (DescendantActivity, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return DescendantActivity{}, false
	}
	defer windows.CloseHandle(snap)
	children := map[uint32][]uint32{}
	alive := map[uint32]bool{}
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		alive[entry.ProcessID] = true
		if entry.ProcessID != entry.ParentProcessID {
			children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
		}
	}
	var out DescendantActivity
	seen := map[uint32]bool{}
	queue := append([]uint32(nil), roots...)
	if roots == nil {
		queue = append(queue, children[uint32(os.Getpid())]...)
	}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		queue = append(queue, children[pid]...)
		if !alive[pid] {
			continue // an exited tracked root: only its children count
		}
		out.Count++
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue
		}
		var creation, exit, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &creation, &exit, &kernel, &user) == nil {
			out.CPU += filetimeDuration(kernel) + filetimeDuration(user)
		}
		out.Memory += workingSet(h)
		windows.CloseHandle(h)
	}
	return out, true
}

func filetimeDuration(ft windows.Filetime) time.Duration {
	return time.Duration((int64(ft.HighDateTime)<<32 | int64(ft.LowDateTime)) * 100)
}

// processMemoryCounters mirrors PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// workingSet is the process's resident memory in bytes (0 when unknown).
func workingSet(h windows.Handle) uint64 {
	if procGetProcessMemoryInfo.Find() != nil {
		return 0
	}
	var c processMemoryCounters
	c.Cb = uint32(unsafe.Sizeof(c))
	if r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.Cb)); r == 0 {
		return 0
	}
	return uint64(c.WorkingSetSize)
}
