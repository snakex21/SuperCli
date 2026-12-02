package ctxexec

import (
	"context"
	"time"
)

// LiveObserver watches one running command: the processes it starts and its
// decoded output as it is written. The background-command monitor uses it to
// keep a command's output in a file and to measure progress without asking a
// model. Calls come from the runner's goroutines; implementations must be
// safe for concurrent use and must not block.
type LiveObserver interface {
	Started(pid int)
	Output(p []byte)
}

type liveObserverKey struct{}

// WithLiveObserver attaches o to the commands run with ctx.
func WithLiveObserver(ctx context.Context, o LiveObserver) context.Context {
	if o == nil {
		return ctx
	}
	return context.WithValue(ctx, liveObserverKey{}, o)
}

func liveObserverFrom(ctx context.Context) LiveObserver {
	o, _ := ctx.Value(liveObserverKey{}).(LiveObserver)
	return o
}

type timeoutOverrideKey struct{}

// WithTimeoutOverride replaces the timeout_ms of commands run with ctx: the
// background-command monitor owns their lifetime, so the call's timeout_ms
// is its foreground wait and the runner keeps only this backstop.
func WithTimeoutOverride(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, timeoutOverrideKey{}, d)
}

// TimeoutOverride returns the override of ctx, if any, in milliseconds.
func TimeoutOverride(ctx context.Context) (int, bool) {
	d, ok := ctx.Value(timeoutOverrideKey{}).(time.Duration)
	if !ok || d <= 0 {
		return 0, false
	}
	ms := d.Milliseconds()
	if ms > MaxTimeoutMS {
		ms = MaxTimeoutMS
	}
	return int(ms), true
}
