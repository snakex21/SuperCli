package childproc

import (
	"context"
	"os/exec"
	"sync"
	"time"
)

// DescendantActivity is a cheap fingerprint of the work a set of processes
// is doing: their summed CPU time and how many there are. Two readings that
// differ mean one of them ran (or started or ended) between them. ok is false
// where it cannot be measured.
type DescendantActivity struct {
	CPU   time.Duration
	Count int
	// Memory is the summed working set in bytes (0 where unmeasured). It
	// is a fact for load reports only; Count and CPU stay the fingerprint.
	Memory uint64
}

// Descendants reads the activity of every descendant of this process.
func Descendants() (DescendantActivity, bool) { return treeActivity(nil) }

// Tracker records the processes one agent run started (its commands and
// process sessions), so its activity is measured apart from other runs'
// (a worker's no-progress watchdog must not see another worker's build).
type Tracker struct {
	mu   sync.Mutex
	pids map[uint32]struct{}
}

// NewTracker returns an empty tracker.
func NewTracker() *Tracker { return &Tracker{pids: map[uint32]struct{}{}} }

// Add records a started process.
func (t *Tracker) Add(pid int) {
	if t == nil || pid <= 0 {
		return
	}
	t.mu.Lock()
	t.pids[uint32(pid)] = struct{}{}
	t.mu.Unlock()
}

// Activity reads the tracked processes and all their descendants (also those
// whose tracked parent already exited).
func (t *Tracker) Activity() (DescendantActivity, bool) {
	if t == nil {
		return DescendantActivity{}, false
	}
	t.mu.Lock()
	roots := make([]uint32, 0, len(t.pids))
	for pid := range t.pids {
		roots = append(roots, pid)
	}
	t.mu.Unlock()
	if len(roots) == 0 {
		return DescendantActivity{}, true
	}
	return treeActivity(roots)
}

type trackerKey struct{}

// WithTracker attaches a run's process tracker to ctx.
func WithTracker(ctx context.Context, t *Tracker) context.Context {
	if ctx == nil || t == nil {
		return ctx
	}
	return context.WithValue(ctx, trackerKey{}, t)
}

// Track records cmd's started process with the tracker of ctx, if any.
func Track(ctx context.Context, cmd *exec.Cmd) {
	if ctx == nil || cmd == nil || cmd.Process == nil {
		return
	}
	if t, _ := ctx.Value(trackerKey{}).(*Tracker); t != nil {
		t.Add(cmd.Process.Pid)
	}
}
