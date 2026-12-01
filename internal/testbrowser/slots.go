package testbrowser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// Browser slots are machine-wide: go test runs packages in parallel test
// processes, and each process limiting itself still let several packages
// start more headless Chromes together than the machine can start within
// their deadlines. A slot is an exclusive lock on one of N files in the temp
// folder; the operating system releases a lock when its holder exits, so a
// crashed test never leaves a slot taken (no stale PID files).

// slotCount: a quarter of the CPUs (2..6); SUPERCLI_TEST_BROWSERS overrides.
func slotCount() int {
	if n, err := strconv.Atoi(os.Getenv("SUPERCLI_TEST_BROWSERS")); err == nil && n > 0 {
		return n
	}
	return min(6, max(2, runtime.NumCPU()/4))
}

// slotDir holds the lock files, shared by every process of this user. It is
// in the user cache folder, not TMP: tests point TMP at their own temp
// folders, which would give each of them a private pool.
// SUPERCLI_TEST_BROWSER_SLOTS overrides it (tests of the pool itself).
func slotDir() string {
	if dir := os.Getenv("SUPERCLI_TEST_BROWSER_SLOTS"); dir != "" {
		return dir
	}
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "supercli-testbrowser-slots")
	}
	return filepath.Join(os.TempDir(), "supercli-testbrowser-slots")
}

// slot is one held machine-wide browser slot.
type slot struct {
	f    *os.File
	once sync.Once
}

func (s *slot) release() {
	s.once.Do(func() {
		if s.f == nil {
			return // the parent's slot (HoldSlot); the parent releases it
		}
		unlockFile(s.f)
		_ = s.f.Close()
	})
}

// heldSlotEnv marks a child process whose parent already holds a slot for
// the child's browser (HoldSlot).
const heldSlotEnv = "SUPERCLI_TEST_BROWSER_SLOT_HELD"

var parentSlotUsed sync.Once

// parentSlot reports whether this Start may use the slot the parent holds:
// only the first browser of the process; any further one waits normally.
func parentSlot() bool {
	if os.Getenv(heldSlotEnv) != "1" {
		return false
	}
	used := true
	parentSlotUsed.Do(func() { used = false })
	return !used
}

// HoldSlot waits for a machine-wide browser slot on behalf of a child
// process that starts one browser (for example a UI runner binary). Pass env
// in the child's environment so its Start uses this slot instead of queueing
// for another, and start the child's deadline only after HoldSlot returns:
// the wait for the slot is not the child's time. Call release once the child
// has exited.
func HoldSlot(ctx context.Context) (release func(), env string, err error) {
	held, _, err := acquireSlot(ctx)
	if err != nil {
		return nil, "", err
	}
	return held.release, heldSlotEnv + "=1", nil
}

// SlotWait is how long Start waited for this browser's machine-wide slot.
func (b *Browser) SlotWait() time.Duration { return b.waited }

// Context returns ctx with its deadline moved by the time this browser
// waited for its slot, for a test's own waits next to the page calls (the
// page calls do this themselves).
func (b *Browser) Context(ctx context.Context) (context.Context, context.CancelFunc) {
	return shifted(ctx, b.waited)
}

// acquireSlot waits until a slot is free (or ctx is cancelled - not merely
// past its deadline, see Start) and reports how long it waited.
func acquireSlot(ctx context.Context) (*slot, time.Duration, error) {
	start := time.Now()
	if parentSlot() {
		return &slot{}, 0, nil
	}
	n := slotCount()
	if err := os.MkdirAll(slotDir(), 0o755); err != nil {
		return nil, 0, err
	}
	delay := 10 * time.Millisecond
	for {
		for i := 0; i < n; i++ {
			f, err := os.OpenFile(filepath.Join(slotDir(), fmt.Sprintf("slot-%d.lock", i)), os.O_RDWR|os.O_CREATE, 0o644)
			if err != nil {
				return nil, 0, err
			}
			if tryLockFile(f) {
				return &slot{f: f}, time.Since(start), nil
			}
			_ = f.Close()
		}
		if errors.Is(context.Cause(ctx), context.Canceled) {
			return nil, time.Since(start), ctx.Err()
		}
		time.Sleep(delay)
		if delay < 200*time.Millisecond {
			delay *= 2
		}
	}
}

// shifted extends ctx's deadline by the time this browser waited for its
// slot: a test's deadline covers its own browser and page work, not the
// queue behind other tests' browsers. An explicit cancellation of ctx still
// ends the shifted context at once.
func shifted(ctx context.Context, waited time.Duration) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok || waited <= 0 {
		return context.WithCancel(ctx)
	}
	out, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline.Add(waited))
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cancel()
		}
	})
	return out, func() { stop(); cancel() }
}
