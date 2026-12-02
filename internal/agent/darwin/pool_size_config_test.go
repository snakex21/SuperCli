package darwin

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"supercli/internal/agent"
	"supercli/internal/system/config"
)

// runPoolCount runs the tool with raw args and returns how many candidate
// loops were spawned.
func runPoolCount(t *testing.T, fixed int, raw string) int32 {
	t.Helper()
	d := newTestTool(t)
	d.SetPoolSize(fixed)
	d.SetSequential(true)
	var calls int32
	d.SetLoopFactory(func(LoopConfig) (Loop, error) {
		atomic.AddInt32(&calls, 1)
		return &stubLoop{script: []LoopEvent{LoopDoneEvent{Text: "answer"}}}, nil
	})
	res, err := d.Spec().Fn(context.Background(), json.RawMessage(raw))
	if err != nil || res.Err != nil {
		t.Fatalf("%v %+v", err, res)
	}
	return atomic.LoadInt32(&calls)
}

// darwin_pool_size 1..10 overrides whatever pool_size the model passes.
func TestDarwinTool_FixedPoolSizeOverridesModel(t *testing.T) {
	if got := runPoolCount(t, 2, `{"prompt":"x","pool_size":5,"no_worktree":true,"judge":"heuristic"}`); got != 2 {
		t.Fatalf("fixed pool 2 with model pool_size 5 spawned %d", got)
	}
	// Even an out-of-range model value is ignored when the user fixed it.
	if got := runPoolCount(t, 4, `{"prompt":"x","pool_size":50,"no_worktree":true,"judge":"heuristic"}`); got != 4 {
		t.Fatalf("fixed pool 4 with model pool_size 50 spawned %d", got)
	}
}

// darwin_pool_size 0 keeps today's behaviour: the model decides, default 3.
func TestDarwinTool_AutoPoolSizeLetsModelDecide(t *testing.T) {
	if got := runPoolCount(t, 0, `{"prompt":"x","pool_size":2,"no_worktree":true,"judge":"heuristic"}`); got != 2 {
		t.Fatalf("auto with model pool_size 2 spawned %d", got)
	}
	if got := runPoolCount(t, 0, `{"prompt":"x","no_worktree":true,"judge":"heuristic"}`); got != 3 {
		t.Fatalf("auto default spawned %d, want 3", got)
	}
}

// A pool size above the limit is kept as asked; each run says that it runs
// the limit (it was clamped silently).
func TestDarwinTool_PoolSizeAboveLimitIsNotSilent(t *testing.T) {
	d := newTestTool(t)
	d.SetPoolSize(42)
	if d.poolSize != 42 {
		t.Fatalf("poolSize = %d, want 42 as configured", d.poolSize)
	}
	if got := runPoolCount(t, 42, `{"prompt":"x","no_worktree":true,"judge":"heuristic"}`); got != maxPoolSize {
		t.Fatalf("spawned %d, want %d", got, maxPoolSize)
	}
	if n := PoolCappedNotice(42); n != "darwin: requested pool size 42 is above the limit of 10; running 10" {
		t.Fatalf("notice = %q", n)
	}
	d.SetPoolSize(-3)
	if d.poolSize != 0 {
		t.Fatalf("poolSize = %d, want 0", d.poolSize)
	}
}

// darwin_max_steps reaches every candidate's loop (it was a constant 30).
func TestDarwinStepBudgetIsASetting(t *testing.T) {
	agent.ApplyLimits(config.TomlConfig{DarwinMaxSteps: 77})
	t.Cleanup(func() { agent.ApplyLimits(config.TomlConfig{}) })
	d := newTestTool(t)
	d.SetSequential(true)
	var steps int32
	d.SetLoopFactory(func(cfg LoopConfig) (Loop, error) {
		atomic.StoreInt32(&steps, int32(cfg.MaxSteps))
		return &stubLoop{script: []LoopEvent{LoopDoneEvent{Text: "answer"}}}, nil
	})
	if _, err := d.Spec().Fn(context.Background(), json.RawMessage(`{"prompt":"x","pool_size":1,"no_worktree":true,"judge":"heuristic"}`)); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&steps); got != 77 {
		t.Fatalf("candidate MaxSteps = %d, want 77", got)
	}
}
