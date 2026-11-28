// Package maintenance coordinates cancellable, idle-only housekeeping with chats.
package maintenance

import (
	"context"
	"sync"
	"time"
)

var activity struct {
	sync.Mutex
	runs   int
	cancel context.CancelFunc
	done   chan struct{}
	// last: when foreground work (a chat or worker run) last started or
	// ended; zero = none since the process started.
	last time.Time
}

// IdleFor reports how long no chat or worker run has been active (since the
// process started when none ran yet); zero while one runs.
func IdleFor(processStart time.Time) time.Duration {
	activity.Lock()
	defer activity.Unlock()
	if activity.runs > 0 {
		return 0
	}
	since := activity.last
	if since.IsZero() {
		since = processStart
	}
	return time.Since(since)
}

// BeginRun gives foreground work priority. Cancellation interrupts SQLite and
// checkpoint enumeration before the chat proceeds; no new maintenance can enter.
func BeginRun() func() {
	activity.Lock()
	activity.runs++
	activity.last = time.Now()
	done := activity.done
	if activity.cancel != nil {
		activity.cancel()
	}
	activity.Unlock()
	if done != nil {
		<-done
	}
	var once sync.Once
	return func() {
		once.Do(func() { activity.Lock(); activity.runs--; activity.last = time.Now(); activity.Unlock() })
	}
}

// WhileIdle never waits for a chat or another housekeeping task.
func WhileIdle(parent context.Context, fn func(context.Context)) bool {
	activity.Lock()
	if activity.runs != 0 || activity.done != nil {
		activity.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	activity.cancel, activity.done = cancel, done
	activity.Unlock()
	defer func() {
		cancel()
		activity.Lock()
		activity.cancel, activity.done = nil, nil
		close(done)
		activity.Unlock()
	}()
	fn(ctx)
	return true
}
