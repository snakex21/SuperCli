package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/config"
	"supercli/internal/tools"
)

// probeProvider is a mock worker model. Each request it answers with one
// "probe" tool call whose arguments next() chooses from the conversation so
// far, or with a final text when next returns "".
type probeProvider struct {
	calls atomic.Int32
	next  func(msgs []llm.Message, step int) string
	final string
}

func (p *probeProvider) Name() string { return "probe-fixture" }

func (p *probeProvider) Complete(ctx context.Context, msgs []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n := int(p.calls.Add(1))
	ch := make(chan llm.Delta, 2)
	args := p.next(msgs, n)
	go func() {
		defer close(ch)
		if args == "" {
			ch <- llm.Delta{Content: p.final}
			ch <- llm.Delta{FinishReason: "stop", Usage: &llm.Usage{Input: 1, Output: 1, Total: 2}}
			return
		}
		ch <- llm.Delta{ToolCall: &llm.ToolCall{ID: fmt.Sprintf("call-%d", n), Name: "probe", Arguments: args}}
		ch <- llm.Delta{FinishReason: "tool_calls", Usage: &llm.Usage{Input: 1, Output: 1, Total: 2}}
	}()
	return ch, nil
}

// probeRegistry: probe returns its arguments, so distinct arguments are new
// information and identical ones repeat the same result.
func probeRegistry(delay time.Duration) *tools.Registry {
	reg := tools.NewRegistry()
	reg.MustRegister(tools.Tool{
		Name: "probe", Description: "probe", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return tools.Result{}, ctx.Err()
				}
			}
			return tools.Result{Text: "seen " + string(raw)}, nil
		},
	})
	return reg
}

func probeWorker(t *testing.T, p *probeProvider, maxSteps int, delay time.Duration) *Worker {
	t.Helper()
	loop, err := NewLoop(LoopConfig{Provider: p, Registry: probeRegistry(delay), MaxSteps: maxSteps})
	if err != nil {
		t.Fatal(err)
	}
	r := NewWorkerRegistry()
	w := r.Add("code", "integrate the module", loop)
	w.baseDir = t.TempDir()
	return w
}

func msgsHaveText(msgs []llm.Message, text string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Content, text) {
			return true
		}
	}
	return false
}

// There is no fixed step cap any more: a worker making progress (new
// results every step) runs well past the old 300 steps and finishes.
func TestWorkerLongProgressingRunFinishesPastOldStepCap(t *testing.T) {
	const steps = 420
	p := &probeProvider{final: "integration finished", next: func(_ []llm.Message, n int) string {
		if n > steps {
			return ""
		}
		return fmt.Sprintf(`{"part":%d}`, n)
	}}
	w := probeWorker(t, p, 0, 0)
	result, err := runWorkerLoop(context.Background(), w, "do the long integration")
	if err != nil {
		t.Fatalf("run after %d calls: %v", p.calls.Load(), err)
	}
	s := w.Snapshot()
	if s.Status != "done" || !strings.Contains(result, "integration finished") || s.Steps != steps+1 {
		t.Fatalf("status=%q steps=%d result=%q", s.Status, s.Steps, result)
	}
	// The one long turn outgrew the (16k fallback) window: its oldest steps
	// were compacted instead of ending the run; the task message and every
	// kept tool result's call survive.
	compacted := false
	for i, m := range w.Loop.Messages {
		if strings.HasPrefix(m.Content, runningTurnSummaryHeader) {
			compacted = true
			if i == 0 || !isConversationUserTurn(w.Loop.Messages[i-1]) || !strings.Contains(w.Loop.Messages[i-1].Content, "do the long integration") {
				t.Fatal("the task message must stay right before the summary")
			}
		}
	}
	if !compacted {
		t.Fatal("a turn longer than the window was not compacted")
	}
	calls := map[string]bool{}
	for _, m := range w.Loop.Messages {
		for _, c := range m.ToolCalls {
			calls[c.ID] = true
		}
		if m.Role == llm.RoleTool && !calls[m.ToolCallID] {
			t.Fatalf("tool result %s lost its call", m.ToolCallID)
		}
	}
}

// A worker repeating the same call with the same result is not stopped on
// its own: it is paused with its context and its report carries the evidence
// for the coordinator (what repeated, last actions, files changed, progress
// file).
func TestWorkerSuspectedLoopPausesWithEvidence(t *testing.T) {
	p := &probeProvider{final: "done", next: func([]llm.Message, int) string { return `{"path":"same.txt"}` }}
	w := probeWorker(t, p, 0, 0)
	if err := os.WriteFile(filepath.Join(w.baseDir, "STATE.md"), []byte("# State\nstep 3 of 5: wiring the API\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := runWorkerLoop(context.Background(), w, "integrate")
	if err != nil {
		t.Fatalf("a suspected loop is not a failure: %v", err)
	}
	s := w.Snapshot()
	if s.Status != WorkerStatusPausedLoop || !strings.HasPrefix(s.LastError, loopPausePrefix) {
		t.Fatalf("status=%q lastError=%q", s.Status, s.LastError)
	}
	for _, want := range []string{
		"paused: suspected loop", "What repeated:", "repeated the same 1 tool call(s)", "probe ×30",
		"Last 12 actions:", `probe {"path":"same.txt"}`, "Files changed recently: none",
		"Progress file STATE.md", "step 3 of 5", "send_message to " + w.ID, "task_stop",
	} {
		if !strings.Contains(result, want) {
			t.Fatalf("report lacks %q:\n%s", want, result)
		}
	}
	if got := int(p.calls.Load()); got != config.DefaultLoopWindowSteps {
		t.Fatalf("model calls = %d, want the window of %d", got, config.DefaultLoopWindowSteps)
	}
}

// The coordinator resumes a loop-paused worker with guidance; the worker
// follows it and finishes. A false positive resumed as is finishes too.
func TestLoopPausedWorkerResumedFinishes(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"guidance", "You are repeating probe on same.txt; check other.txt instead, then finish."},
		{"false positive", "This was a false positive: continue as you were."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &probeProvider{final: "finished after the resume"}
			p.next = func(msgs []llm.Message, n int) string {
				if msgsHaveText(msgs, tc.message) {
					if n%2 == 0 {
						return `{"path":"other.txt"}`
					}
					return ""
				}
				return `{"path":"same.txt"}`
			}
			w := probeWorker(t, p, 0, 0)
			if _, err := runWorkerLoop(context.Background(), w, "integrate"); err != nil || w.status() != WorkerStatusPausedLoop {
				t.Fatalf("first run: %v %q", err, w.status())
			}
			result, err := runWorkerLoop(context.Background(), w, tc.message)
			if err != nil || w.status() != "done" || !strings.Contains(result, "finished after the resume") {
				t.Fatalf("resumed run = %q / %v / %q", result, err, w.status())
			}
		})
	}
}

// The coordinator may stop a paused worker: it has no run to cancel, the
// decision is saved as its state.
func TestCoordinatorStopsLoopPausedWorker(t *testing.T) {
	p := &probeProvider{final: "done", next: func([]llm.Message, int) string { return `{"path":"same.txt"}` }}
	w := probeWorker(t, p, 0, 0)
	if _, err := runWorkerLoop(context.Background(), w, "integrate"); err != nil || w.status() != WorkerStatusPausedLoop {
		t.Fatalf("first run: %v %q", err, w.status())
	}
	if err := w.registry.Stop(w.ID); err != nil {
		t.Fatalf("stop a paused worker: %v", err)
	}
	if s := w.Snapshot(); s.Status != "stopped" || !strings.Contains(s.LastError, "stopped by the coordinator while paused") {
		t.Fatalf("after stop: %q %q", s.Status, s.LastError)
	}
	// And an automatic turn may decide it.
	l, _, _ := autoResumeLoop(t, map[string][2]string{"worker-9": {WorkerStatusPausedLoop, loopPausePrefix + "stopped — loop: x"}})
	stop := llm.ToolCall{Name: "task_stop", Arguments: `{"task_id":"worker-9"}`}
	if r := l.wakeResumeRefusal(stop); r != "" {
		t.Fatalf("automatic turn may stop a paused worker: %q", r)
	}
}

// An automatic turn may resume a loop-paused worker at most MaxLoopResumes
// times per task, whatever the new evidence; then it must report to the
// user. A budget pause is resumable too, within the interruption cap.
func TestAutomaticTurnResumesPausedWorkersWithinCaps(t *testing.T) {
	workers := map[string][2]string{
		"worker-1": {WorkerStatusPausedLoop, loopPausePrefix + "stopped — loop: the same probe"},
		"worker-2": {WorkerStatusPaused, stepBudgetError(80).Error()},
		"worker-3": {WorkerStatusPaused, (&BudgetError{Kind: "time", Limit: 30}).Error()},
	}
	l, _, _ := autoResumeLoop(t, workers)
	for i := 1; i <= MaxLoopResumes; i++ {
		if r := l.wakeResumeRefusal(resumeCall("worker-1")); r != "" {
			t.Fatalf("loop resume %d refused: %q", i, r)
		}
		// The next pause has other evidence; the cap is per task.
		workers["worker-1"] = [2]string{WorkerStatusPausedLoop, fmt.Sprintf("%sstopped — loop: round %d", loopPausePrefix, i)}
	}
	r := l.wakeResumeRefusal(resumeCall("worker-1"))
	if !strings.Contains(r, "after suspected loops (limit 2 per task)") || !strings.Contains(r, "report to the user") {
		t.Fatalf("cap reached: %q", r)
	}
	for _, id := range []string{"worker-2", "worker-3"} {
		if r := l.wakeResumeRefusal(resumeCall(id)); r != "" {
			t.Fatalf("budget pause of %s refused: %q", id, r)
		}
	}
}

// The budgets are off by default (only the internal backstop applies); a
// step or time budget pauses the worker neutrally, resumable.
func TestWorkerBudgets(t *testing.T) {
	if DefaultMaxSteps != HardStepBackstop || HardStepBackstop < 10_000 || WorkerTimeBudget() != 0 {
		t.Fatalf("defaults: steps %d backstop %d time %v", DefaultMaxSteps, HardStepBackstop, WorkerTimeBudget())
	}
	distinct := func(_ []llm.Message, n int) string { return fmt.Sprintf(`{"part":%d}`, n) }

	t.Run("steps", func(t *testing.T) {
		w := probeWorker(t, &probeProvider{next: distinct}, 40, 0)
		result, err := runWorkerLoop(context.Background(), w, "integrate")
		if err != nil || w.status() != WorkerStatusPaused || !strings.Contains(result, "paused at the step budget of 40 steps") ||
			!strings.Contains(result, "send_message to "+w.ID) {
			t.Fatalf("step budget: %q / %v / %q", result, err, w.status())
		}
		if !strings.Contains(stepBudgetError(HardStepBackstop).Error(), "internal safety backstop") {
			t.Fatal("the backstop names itself")
		}
	})
	t.Run("time", func(t *testing.T) {
		SetWorkerTimeBudget(150 * time.Millisecond)
		defer SetWorkerTimeBudget(0)
		w := probeWorker(t, &probeProvider{next: distinct}, 0, 20*time.Millisecond)
		result, err := runWorkerLoop(context.Background(), w, "integrate")
		if err != nil || w.status() != WorkerStatusPaused || !strings.Contains(result, "time budget") {
			t.Fatalf("time budget: %q / %v / %q", result, err, w.status())
		}
	})
}
