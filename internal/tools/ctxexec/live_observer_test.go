package ctxexec

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"supercli/internal/system/childproc"
)

// TestLiveObserverHelper is the child: it prints, then blocks until killed.
func TestLiveObserverHelper(t *testing.T) {
	if os.Getenv("SUPERCLI_LIVE_OBSERVER_HELPER") == "" {
		return
	}
	fmt.Println("hello from the child")
	time.Sleep(time.Minute)
	os.Exit(0)
}

type liveRecorder struct {
	mu      sync.Mutex
	tracker *childproc.Tracker
	out     strings.Builder
	pids    []int
}

func (r *liveRecorder) Started(pid int) {
	r.mu.Lock()
	r.pids = append(r.pids, pid)
	r.mu.Unlock()
	r.tracker.Add(pid)
}

func (r *liveRecorder) Output(p []byte) { r.mu.Lock(); r.out.Write(p); r.mu.Unlock() }

func (r *liveRecorder) text() string { r.mu.Lock(); defer r.mu.Unlock(); return r.out.String() }

// A running command reports its process and its output live; its process
// tree is measurable (Windows: job tree via Toolhelp) and cancelling the
// run stops it.
func TestLiveObserverSeesProcessAndOutput(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rec := &liveRecorder{tracker: childproc.NewTracker()}
	ctx, cancel := context.WithCancel(WithLiveObserver(context.Background(), rec))
	defer cancel()
	runner := New(t.TempDir())
	done := make(chan *Result, 1)
	go func() {
		res, _ := runner.Run(ctx, &Request{Command: []string{exe, "-test.run=^TestLiveObserverHelper$"},
			EnvExtra: []string{"SUPERCLI_LIVE_OBSERVER_HELPER=1"}})
		done <- res
	}()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(rec.text(), "hello from the child") {
		if time.Now().After(deadline) {
			t.Fatalf("no live output; got %q", rec.text())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "linux" {
		if act, ok := rec.tracker.Activity(); runtime.GOOS == "windows" && (!ok || act.Count < 1) {
			t.Fatalf("process tree not measurable: %+v ok=%v", act, ok)
		}
	}
	cancel()
	select {
	case res := <-done:
		if res == nil || res.Execution == nil || res.Execution.MaxQuiet <= 0 {
			t.Fatalf("result %+v", res)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancel did not stop the command")
	}
}
