package sysload

import (
	"strings"
	"testing"
)

func TestRealSnapshotIsPlausible(t *testing.T) {
	s := (&sampler{}).Snapshot()
	if s.Cores <= 0 {
		t.Fatalf("cores %d", s.Cores)
	}
	if s.CPUPercent > 100 {
		t.Fatalf("cpu %v", s.CPUPercent)
	}
	if s.MemTotal > 0 && s.MemUsed > s.MemTotal {
		t.Fatalf("mem %d/%d", s.MemUsed, s.MemTotal)
	}
}

func TestFixedProviderAndLine(t *testing.T) {
	SetProvider(Fixed{Cores: 16, CPUPercent: 92, SaturatedCores: 14, MemUsed: 41 << 30, MemTotal: 64 << 30, DiskBusy: -1})
	defer SetProvider(nil)
	line := Read().Line()
	if !strings.Contains(line, "CPU 92% (16 threads, 14 saturated)") || !strings.Contains(line, "RAM 41.0/64.0 GB") {
		t.Fatalf("line %q", line)
	}
}
