package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"supercli/internal/system/childproc"
)

// Worker run limits (Minecraft-session audit). A fixed 150-minute wall clock
// killed workers in the middle of long, healthy builds. A worker is now
// stopped by a no-progress watchdog instead: only after N minutes (default
// 30) with no model reply, no finished tool call, and no output or CPU from
// child processes. A very large absolute cap (default 24 h) stays as the
// last safety net. Both are settings.

const (
	DefaultWorkerIdleLimit     = 30 * time.Minute
	DefaultWorkerAbsoluteLimit = 24 * time.Hour
)

var (
	workerIdleLimit     atomic.Int64
	workerAbsoluteLimit atomic.Int64
	// workerWatchdogTick is how often the watchdog looks (a variable for tests).
	workerWatchdogTick = 30 * time.Second
	// childActivity reads the CPU of the processes one worker run started
	// (a variable for tests).
	childActivity = func(t *childproc.Tracker) (childproc.DescendantActivity, bool) { return t.Activity() }
)

func init() {
	workerIdleLimit.Store(int64(DefaultWorkerIdleLimit))
	workerAbsoluteLimit.Store(int64(DefaultWorkerAbsoluteLimit))
}

// SetWorkerLimits sets the no-progress limit and the absolute run cap of
// worker runs started from now on (zero or negative keeps the default).
func SetWorkerLimits(idle, absolute time.Duration) {
	if idle <= 0 {
		idle = DefaultWorkerIdleLimit
	}
	if absolute <= 0 {
		absolute = DefaultWorkerAbsoluteLimit
	}
	workerIdleLimit.Store(int64(idle))
	workerAbsoluteLimit.Store(int64(absolute))
}

// WorkerLimits returns the current no-progress limit and absolute cap.
func WorkerLimits() (idle, absolute time.Duration) {
	return time.Duration(workerIdleLimit.Load()), time.Duration(workerAbsoluteLimit.Load())
}

// errWorkerNoProgress is the cancel cause of a run the watchdog stopped.
var errWorkerNoProgress = errors.New("no progress")

// WorkerNoProgressError says the no-progress watchdog stopped a worker. Keep
// its text in step with humanWorkerError in 04-transcript.js.
type WorkerNoProgressError struct {
	ID   string
	Idle time.Duration
}

func (e *WorkerNoProgressError) Error() string {
	return fmt.Sprintf("SuperCli stopped this worker: no progress for %d min (no model reply, no finished tool call, no output or CPU from its commands). "+
		"Its conversation is kept: send_message to %s continues it.", int(e.Idle.Round(time.Minute)/time.Minute), e.ID)
}

func (e *WorkerNoProgressError) Is(target error) bool { return target == errWorkerNoProgress }

// IsWorkerNoProgress reports whether err is a watchdog stop.
func IsWorkerNoProgress(err error) bool { return errors.Is(err, errWorkerNoProgress) }

// workerWatchdog watches one worker run.
type workerWatchdog struct {
	id     string
	idle   time.Duration
	cancel context.CancelCauseFunc
	last   atomic.Int64 // unix nanos of the last progress
	paused atomic.Bool  // waiting for the network: its own limit applies
	// waiting: the run's answer waits for its background commands; their
	// own monitor (bgcmd) reports a hang to the model, nothing stops here.
	waiting atomic.Bool
	// queued counts tool calls waiting for another worker's bench slot:
	// waiting there is not a stall.
	queued atomic.Int32
	inflight atomic.Int32
	// procs: the processes this run started (its ctx_execute, process_session
	// and shell commands). Only their CPU counts: another worker's build
	// must not keep a hung worker alive.
	procs *childproc.Tracker
	fired  atomic.Bool
	stop   chan struct{}
	once   sync.Once
	child  childproc.DescendantActivity
	known  bool
}

func startWorkerWatchdog(id string, cancel context.CancelCauseFunc) *workerWatchdog {
	idle, _ := WorkerLimits()
	d := &workerWatchdog{id: id, idle: idle, cancel: cancel, stop: make(chan struct{}), procs: childproc.NewTracker()}
	d.last.Store(time.Now().UnixNano())
	d.child, d.known = childActivity(d.procs)
	tick := min(workerWatchdogTick, max(idle/4, 10*time.Millisecond))
	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-d.stop:
				return
			case now := <-t.C:
				d.check(now)
			}
		}
	}()
	return d
}

// progress records any sign of life of the run.
func (d *workerWatchdog) progress() {
	if d != nil {
		d.last.Store(time.Now().UnixNano())
	}
}

func (d *workerWatchdog) toolStarted() {
	if d != nil {
		d.inflight.Add(1)
		d.progress()
	}
}

func (d *workerWatchdog) toolDone() {
	if d != nil {
		if d.inflight.Add(-1) < 0 {
			d.inflight.Store(0)
		}
		d.progress()
	}
}

// benchWait marks a tool call queued behind the bench slot (true) or no
// longer (false).
func (d *workerWatchdog) benchWait(waiting bool) {
	if d == nil {
		return
	}
	if waiting {
		d.queued.Add(1)
	} else if d.queued.Add(-1) < 0 {
		d.queued.Store(0)
	}
	d.progress()
}

func (d *workerWatchdog) networkWait(waiting bool) {
	if d == nil {
		return
	}
	d.paused.Store(waiting)
	d.progress()
}

// delegatedWait marks the run waiting (no model call) for its background
// commands or workers.
func (d *workerWatchdog) delegatedWait(waiting bool) {
	if d == nil {
		return
	}
	d.waiting.Store(waiting)
	d.progress()
}

func (d *workerWatchdog) check(now time.Time) {
	if d.fired.Load() {
		return
	}
	// This run's processes that used CPU (or started or ended) since the
	// last look are progress: a long build with no output is still working.
	if cur, ok := childActivity(d.procs); ok {
		if d.known && (cur.CPU != d.child.CPU || cur.Count != d.child.Count) {
			d.progress()
		}
		d.child, d.known = cur, true
	}
	if d.paused.Load() || d.waiting.Load() || d.queued.Load() > 0 {
		d.progress()
		return
	}
	if now.Sub(time.Unix(0, d.last.Load())) < d.idle {
		return
	}
	d.fired.Store(true)
	d.cancel(&WorkerNoProgressError{ID: d.id, Idle: d.idle})
}

func (d *workerWatchdog) close() {
	if d != nil {
		d.once.Do(func() { close(d.stop) })
	}
}

// err returns the watchdog's stop error when it ended the run.
func (d *workerWatchdog) err() error {
	if d == nil || !d.fired.Load() {
		return nil
	}
	return &WorkerNoProgressError{ID: d.id, Idle: d.idle}
}
