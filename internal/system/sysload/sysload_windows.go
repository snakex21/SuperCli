//go:build windows

package sysload

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemProcessorPerformanceInformation mirrors
// SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION (NtQuerySystemInformation class 8).
// KernelTime includes IdleTime.
type systemProcessorPerformanceInformation struct {
	IdleTime       int64
	KernelTime     int64
	UserTime       int64
	DpcTime        int64
	InterruptTime  int64
	InterruptCount uint32
	_              uint32
}

func readCPUTimes() ([]cpuTimes, bool) {
	buf := make([]systemProcessorPerformanceInformation, 1024)
	var ret uint32
	size := uint32(len(buf)) * uint32(unsafe.Sizeof(buf[0]))
	if err := windows.NtQuerySystemInformation(windows.SystemProcessorPerformanceInformation, unsafe.Pointer(&buf[0]), size, &ret); err != nil {
		return nil, false
	}
	n := int(ret / uint32(unsafe.Sizeof(buf[0])))
	if n <= 0 {
		return nil, false
	}
	out := make([]cpuTimes, n)
	for i := 0; i < n; i++ {
		total := buf[i].KernelTime + buf[i].UserTime
		out[i] = cpuTimes{busy: time.Duration(total-buf[i].IdleTime) * 100, total: time.Duration(total) * 100}
	}
	return out, true
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

var procGlobalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func readMemory() (used, total uint64) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 0, 0
	}
	return m.TotalPhys - m.AvailPhys, m.TotalPhys
}
