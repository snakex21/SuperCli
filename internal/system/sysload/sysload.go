// Package sysload reads a cheap snapshot of the machine's load: total and
// per-core CPU use and memory. It supplies facts only. Nothing in SuperCli
// limits or queues work by these numbers; a coordinator or worker model reads
// them and decides whether to start heavy work now or later.
package sysload

import (
	"fmt"
	"runtime"
	"sync"
	"time"
)

// Snapshot is the machine load at one moment. Unknown values are negative
// (CPU, disk) or zero (memory) where the platform cannot measure them.
type Snapshot struct {
	At             time.Time
	Cores          int       // logical processors
	CPUPercent     float64   // whole machine, 0..100; <0 unknown
	PerCore        []float64 // per logical processor, 0..100
	SaturatedCores int       // cores at or above SaturatedPercent
	MemUsed        uint64    // bytes
	MemTotal       uint64    // bytes
	DiskBusy       float64   // percent of time the disks were busy; <0 unknown
}

// SaturatedPercent: a core this busy has no room for another thread.
const SaturatedPercent = 90

// Provider reads snapshots (tests replace it with a fixed one).
type Provider interface {
	Snapshot() Snapshot
}

var (
	providerMu sync.Mutex
	provider   Provider = &sampler{}
)

// SetProvider replaces the snapshot source (tests); nil restores the default.
func SetProvider(p Provider) {
	providerMu.Lock()
	defer providerMu.Unlock()
	if p == nil {
		p = &sampler{}
	}
	provider = p
}

// Read returns the current snapshot.
func Read() Snapshot {
	providerMu.Lock()
	p := provider
	providerMu.Unlock()
	return p.Snapshot()
}

// cpuTimes are cumulative busy and total times of one processor.
type cpuTimes struct{ busy, total time.Duration }

// sampler computes CPU use from the difference between two readings of the
// cumulative counters. A reading at most maxAge old is reused as the base;
// otherwise it reads twice, baseWait apart (one short pause on demand, no
// background thread).
type sampler struct {
	mu     sync.Mutex
	prev   []cpuTimes
	prevAt time.Time
	cached Snapshot
}

const (
	cacheFor = 2 * time.Second
	maxAge   = time.Minute
	baseWait = 250 * time.Millisecond
)

func (s *sampler) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.cached.At.IsZero() && now.Sub(s.cached.At) < cacheFor {
		return s.cached
	}
	snap := Snapshot{At: now, Cores: runtime.NumCPU(), CPUPercent: -1, DiskBusy: -1}
	cur, ok := readCPUTimes()
	if ok && (s.prev == nil || now.Sub(s.prevAt) > maxAge || len(s.prev) != len(cur)) {
		s.prev, s.prevAt = cur, now
		time.Sleep(baseWait)
		cur, ok = readCPUTimes()
		now = time.Now()
	}
	if ok && len(cur) == len(s.prev) && len(cur) > 0 {
		var busy, total time.Duration
		snap.PerCore = make([]float64, len(cur))
		for i := range cur {
			db, dt := cur[i].busy-s.prev[i].busy, cur[i].total-s.prev[i].total
			if dt > 0 {
				snap.PerCore[i] = clampPercent(100 * float64(db) / float64(dt))
			}
			if snap.PerCore[i] >= SaturatedPercent {
				snap.SaturatedCores++
			}
			busy += db
			total += dt
		}
		if total > 0 {
			snap.CPUPercent = clampPercent(100 * float64(busy) / float64(total))
		}
		snap.Cores = len(cur)
		s.prev, s.prevAt = cur, now
	}
	snap.MemUsed, snap.MemTotal = readMemory()
	snap.At = now
	s.cached = snap
	return snap
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// GiB formats bytes as gigabytes with one decimal.
func GiB(b uint64) string { return fmt.Sprintf("%.1f", float64(b)/(1<<30)) }

// Line is the one-line summary of s for a model ("CPU 92% (16 threads, 14
// saturated), RAM 41.0/64.0 GB").
func (s Snapshot) Line() string {
	line := "CPU unknown"
	if s.CPUPercent >= 0 {
		line = fmt.Sprintf("CPU %.0f%% (%d threads, %d saturated)", s.CPUPercent, s.Cores, s.SaturatedCores)
	}
	if s.MemTotal > 0 {
		line += fmt.Sprintf(", RAM %s/%s GB", GiB(s.MemUsed), GiB(s.MemTotal))
	}
	if s.DiskBusy >= 0 {
		line += fmt.Sprintf(", disk busy %.0f%%", s.DiskBusy)
	}
	return line
}

// Fixed is a Provider returning one snapshot (tests).
type Fixed Snapshot

// Snapshot returns the fixed snapshot.
func (f Fixed) Snapshot() Snapshot { return Snapshot(f) }
