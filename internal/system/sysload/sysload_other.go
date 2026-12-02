//go:build !windows && !linux

package sysload

func readCPUTimes() ([]cpuTimes, bool) { return nil, false }

func readMemory() (used, total uint64) { return 0, 0 }
