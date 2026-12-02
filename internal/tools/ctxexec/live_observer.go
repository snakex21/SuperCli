package ctxexec

import "context"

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
