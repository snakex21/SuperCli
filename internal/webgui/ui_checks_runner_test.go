package webgui

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"supercli/internal/system/childproc"
	"supercli/internal/testbrowser"
)

// uiChecksOutput collects the runner's merged output and notices its
// "ui-checks-ready" line (the browser is up).
type uiChecksOutput struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	ready chan struct{}
	at    time.Time // when ready closed
	once  sync.Once
}

func (o *uiChecksOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.buf.Write(p)
	if bytes.Contains(o.buf.Bytes(), []byte("ui-checks-ready")) {
		o.once.Do(func() { o.at = time.Now(); close(o.ready) })
	}
	return n, err
}

func (o *uiChecksOutput) bytes() []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]byte(nil), o.buf.Bytes()...)
}

// runUIChecks runs the test-built ui-checks runner. limit is the check's own
// time and starts only once the runner holds its browser slot and its
// browser is up: the queue behind other tests' browsers and Chrome's startup
// on a loaded machine are not the check's time (startup has its own bound in
// testbrowser.Start, and the test's deadline bounds everything). The runner
// enforces limit itself; the parent only kills a runner that outlives it by
// a quarter, so the runner's own failure report normally gets through.
// uiChecksHangLimit bounds a ui-checks runner once its browser is up: page
// load, app boot and the whole scripted flow. It only catches a hang. What
// the product must do at once (Stop hides and clears busy in the click, the
// next prompt is kept) is asserted inside the flow; its timings are logged.
// 20-25 s ran out once at GOMAXPROCS=4 on 4 cores with the package running
// alongside, where the same check usually takes 2-8 s.
const uiChecksHangLimit = 90 * time.Second

func runUIChecks(t *testing.T, runner string, limit time.Duration, args ...string) ([]byte, error) {
	t.Helper()
	queued := time.Now()
	releaseSlot, slotEnv, err := testbrowser.HoldSlot(t.Context())
	if err != nil {
		return nil, err
	}
	defer releaseSlot()
	slotWait := time.Since(queued)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, runner, append(args, "-timeout", limit.String())...)
	cmd.Env = append(os.Environ(), slotEnv)
	out := &uiChecksOutput{ready: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = out, out
	childproc.HideWindow(cmd)
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		select {
		case <-out.ready:
			select {
			case <-time.After(limit + limit/4):
				cancel()
			case <-exited:
			}
		case <-exited:
		}
	}()
	err = cmd.Wait()
	close(exited)
	out.mu.Lock()
	readyAt := out.at
	out.mu.Unlock()
	if !readyAt.IsZero() {
		at := readyAt.Sub(started)
		t.Logf("ui-checks: slot wait %v (held by the test), runner up after %v, check %v",
			slotWait.Round(time.Millisecond), at.Round(time.Millisecond), (time.Since(started) - at).Round(time.Millisecond))
	} else {
		t.Logf("ui-checks: slot wait %v (held by the test), runner exited after %v without its browser up",
			slotWait.Round(time.Millisecond), time.Since(started).Round(time.Millisecond))
	}
	return out.bytes(), err
}
