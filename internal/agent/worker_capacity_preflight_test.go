package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

// An inline task blocks the coordinator until it has run, so over the
// worker limit it is neither refused (the old "worker limit reached") nor
// queued behind workers that may wait on the coordinator: it starts at once
// and the coordinator's result says why.
func TestInlineTaskOverLimitStartsAndSaysWhy(t *testing.T) {
	var providers []llm.Provider
	at := newModelTestTool(t, &providers)
	at.Workers.maxActive = 1
	existing := at.Workers.Add("general", "existing", nil)
	existing.setState(func(w *Worker) { w.Status = "running" })
	at.WorkerProvider = &stubReplyProvider{name: "selected-worker", reply: "done"}
	done := make(chan tools.Result, 1)
	go func() {
		result, err := at.execute(context.Background(), json.RawMessage("{\"prompt\":\"inspect\"}"))
		if err != nil {
			result.Err = err
		}
		done <- result
	}()
	select {
	case r := <-done:
		if r.Err != nil || strings.Contains(r.Text, "worker limit reached") {
			t.Fatalf("inline task: %q %v", r.Text, r.Err)
		}
		if !strings.Contains(r.Text, "started over the limit (1 workers running, limit 1") || !strings.Contains(r.Text, "coordinator -> worker-") {
			t.Fatalf("the coordinator was not told why: %q", r.Text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the inline task waited behind the running worker")
	}
	if existing.status() != "running" {
		t.Fatal("the running worker was disturbed")
	}
}

// The registry queues over the limit (first come, first served), does not
// count waiting workers as active, and a stop ends a waiting worker.
func TestWorkerRegistryQueuesOverTheLimit(t *testing.T) {
	r := NewWorkerRegistry()
	r.maxActive = 1
	a, err := r.TryAdd("code", "a", nil)
	if err != nil || a.waitingForSlot() {
		t.Fatalf("first worker: %v waiting=%v", err, a.waitingForSlot())
	}
	b, err := r.TryAdd("code", "b", nil)
	if err != nil || !b.waitingForSlot() {
		t.Fatalf("second worker over a cap of 1: %v waiting=%v", err, b.waitingForSlot())
	}
	c, _ := r.TryAdd("code", "c", nil)
	if !c.waitingForSlot() {
		t.Fatal("third worker not queued")
	}
	if facts := r.queuedFacts(b); !strings.Contains(facts, "1 workers running, limit 1") || !strings.Contains(facts, "nothing was refused") {
		t.Fatalf("facts = %q", facts)
	}
	if n := WorkerQueuedNotice(b.ID, 1, 1); n != b.ID+" is waiting for a free slot (1 running, limit 1)" {
		t.Fatalf("notice = %q", n)
	}
	saved := workerSlotPoll
	workerSlotPoll = 2 * time.Millisecond
	t.Cleanup(func() { workerSlotPoll = saved })
	got := make(chan string, 2)
	for _, w := range []*Worker{c, b} {
		w := w
		go func() {
			if err := r.waitForSlot(context.Background(), w, nil); err == nil {
				got <- w.ID
				w.setState(func(w *Worker) { w.Status = "running" })
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	a.setState(func(w *Worker) { w.Status = "done" })
	select {
	case id := <-got:
		if id != b.ID {
			t.Fatalf("slot went to %s, want the older waiter %s", id, b.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no waiter got the free slot")
	}
	if err := r.Stop(c.ID); err != nil {
		t.Fatalf("stop a waiting worker: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for c.Snapshot().Status != "stopped" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if s := c.Snapshot(); s.Status != "stopped" || s.WaitingSlot || !strings.Contains(s.LastError, "waiting for a free worker slot") {
		t.Fatalf("stopped waiter: %+v", s)
	}
}

// A follow-up over the limit waits too (it was refused).
func TestContinuationOverLimitIsQueued(t *testing.T) {
	r := NewWorkerRegistry()
	r.maxActive = 1
	busy, _ := r.TryAdd("code", "busy", nil)
	busy.setState(func(w *Worker) { w.Status = "running" })
	idle := r.Add("code", "idle", nil)
	idle.setState(func(w *Worker) { w.Status = "done" })
	if err := r.startContinuation(idle); err != nil {
		t.Fatalf("follow-up refused: %v", err)
	}
	if !idle.waitingForSlot() {
		t.Fatal("follow-up over the limit is not waiting")
	}
}

// The auto limit in force is the computed one (worker_autolimit.go).
func TestAutoParallelAgentsLimit(t *testing.T) {
	fixedAutoLimit(t, 3)
	t.Setenv("SUPERCLI_MAX_ACTIVE_WORKERS", "")
	r := NewWorkerRegistry()
	r.SetConcurrencyLimits(nil, nil)
	if max, _ := r.ConcurrencyLimits(); max != 3 {
		t.Fatalf("auto cap = %d, want 3", max)
	}
	for i := 0; i < 3; i++ {
		if w, _ := r.TryAdd("code", fmt.Sprint(i), nil); w.waitingForSlot() {
			t.Fatalf("worker %d queued under the auto cap", i)
		}
	}
	if w, _ := r.TryAdd("code", "x", nil); !w.waitingForSlot() {
		t.Fatal("fourth worker not queued at an auto cap of 3")
	}
}

func TestTaskCapacityNilAndUnlimitedRegistry(t *testing.T) {
	for _, nilRegistry := range []bool{false, true} {
		t.Run(fmt.Sprintf("nil=%v", nilRegistry), func(t *testing.T) {
			var providers []llm.Provider
			at := newModelTestTool(t, &providers)
			if nilRegistry {
				at.Workers = nil
			} else {
				at.Workers.maxActive = 0
				at.Workers.Add("general", "existing", nil)
			}
			result, err := at.execute(context.Background(), json.RawMessage("{\"prompt\":\"inspect\"}"))
			if err != nil || result.Err != nil || len(providers) != 1 {
				t.Fatalf("task: %v / %v; loops=%d", err, result.Err, len(providers))
			}
		})
	}
}
