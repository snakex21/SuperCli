package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/config"
	"supercli/internal/tools"
)

// benchKey is the test's own slot; a slot still held when the test ends is
// released, so -count=N runs start clean (a held slot used to make the next
// run's acquire wait for the limit).
func benchKey(t *testing.T) string {
	key := "test:" + t.Name()
	t.Cleanup(func() {
		if holder := BenchSlotOf(key).Holder; holder != "" {
			releaseBenchSlot(key, holder)
		}
	})
	return key
}

func benchCall(name, args string) llm.ToolCall {
	return llm.ToolCall{ID: "c-" + name, Name: name, Arguments: args}
}

var zigBuild = benchCall("ctx_execute", `{"command":["zig","build","-Doptimize=ReleaseFast"]}`)

func TestHeavyCommandClassification(t *testing.T) {
	for _, tc := range []llm.ToolCall{
		zigBuild,
		benchCall("ctx_execute", `{"command":["go","test","./..."]}`),
		benchCall("ctx_execute", `{"command":["cmd","/c","gradlew.bat","build"]}`),
		benchCall("ctx_execute", `{"command":["python","scripts/bench_fps.py"]}`),
		benchCall("process_session", `{"action":"start","command":["cargo","build"]}`),
		benchCall("ctx_execute", `{"command":["git","status"],"heavy":true}`),
	} {
		if !heavyToolCall(tc) {
			t.Errorf("not heavy: %s", tc.Arguments)
		}
	}
	for _, tc := range []llm.ToolCall{
		benchCall("ctx_execute", `{"command":["git","status"]}`),
		benchCall("ctx_execute", `{"command":["zig","build"],"heavy":false}`),
		benchCall("process_session", `{"action":"wait","id":"p1"}`),
		benchCall("read_lines", `{"file":"build.zig"}`),
		benchCall("patch_file", `{"path":"src/main.zig"}`),
	} {
		if heavyToolCall(tc) {
			t.Errorf("heavy: %s %s", tc.Name, tc.Arguments)
		}
	}
}

// A holds the slot: B's build is queued (the wait is reported), light tools
// are not, and the build starts right after A releases.
func TestBenchSlotQueuesOthersHeavyCommandsUntilRelease(t *testing.T) {
	wait := time.Minute
	key := benchKey(t)
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", wait); err != nil {
		t.Fatal(err)
	}
	// Light tools and A's own build go on.
	for _, tc := range []llm.ToolCall{benchCall("read_lines", `{"file":"a"}`), benchCall("ctx_execute", `{"command":["git","diff"]}`)} {
		done, err := benchGate(context.Background(), key, "worker-B", tc, nil, func(bool) {})
		if err != nil {
			t.Fatal(err)
		}
		done()
	}
	done, _ := benchGate(context.Background(), key, "worker-A", zigBuild, nil, func(bool) {})
	done()
	var waits atomic.Int32
	var lastHolder atomic.Value
	started := make(chan time.Time, 1)
	go func() {
		done, err := benchGate(context.Background(), key, "worker-B", zigBuild, func(holder string, _ time.Duration) {
			waits.Add(1)
			lastHolder.Store(holder)
		}, func(bool) {})
		if err == nil {
			started <- time.Now()
			done()
		}
	}()
	select {
	case <-started:
		t.Fatal("B's build started while A held the slot")
	case <-time.After(300 * time.Millisecond):
	}
	if waits.Load() == 0 || lastHolder.Load() != "worker-A" {
		t.Fatal("the queue wait was not reported with the holder")
	}
	released := time.Now()
	if !releaseBenchSlot(key, "worker-A") {
		t.Fatal("release failed")
	}
	select {
	case at := <-started:
		if at.Sub(released) > time.Second {
			t.Fatalf("B started %v after the release", at.Sub(released))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("B's build never started after the release")
	}
	if !strings.Contains(benchWaitText("worker-527", 72*time.Second), "worker-527 (1:12)") {
		t.Fatal("queue text")
	}
}

// Acquire waits for the other workers' running heavy commands, at most the
// acquire limit; a slot held by another worker is not taken after the wait.
func TestBenchSlotAcquireWaitIsBounded(t *testing.T) {
	key := benchKey(t)
	// B's build is running: A waits for it, then takes the slot. The limit
	// is far away, so only B's end can let A in (ordering, not a timing
	// window: a 60-180 ms window failed under machine load).
	wait := time.Minute
	doneB, _ := benchGate(context.Background(), key, "worker-B", zigBuild, nil, func(bool) {})
	var released atomic.Bool
	go func() { time.Sleep(80 * time.Millisecond); released.Store(true); doneB() }()
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", wait); err != nil {
		t.Fatal(err)
	}
	if !released.Load() {
		t.Fatal("acquire took the slot while B's build was still running")
	}
	// A build that never ends: the acquire takes the slot after the limit.
	wait = 200 * time.Millisecond
	releaseBenchSlot(key, "worker-A")
	stuck, _ := benchGate(context.Background(), key, "worker-B", zigBuild, nil, func(bool) {})
	defer stuck()
	start := time.Now()
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", wait); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 200*time.Millisecond {
		t.Fatalf("bounded acquire gave up after %v, before the limit", took)
	}
	// Held by A: C gives up after the limit.
	if _, err := acquireBenchSlot(context.Background(), key, "worker-C", wait); err == nil || !strings.Contains(err.Error(), "worker-A") {
		t.Fatalf("C took a held slot: %v", err)
	}
}

// A hung benchmark never blocks everyone: the slot frees itself after the
// maximum hold and the queued build starts.
func TestBenchSlotMaxHold(t *testing.T) {
	wait := time.Minute
	SetBenchSlotMaxHold(150 * time.Millisecond)
	defer SetBenchSlotMaxHold(0)
	key := benchKey(t)
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", wait); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	done, err := benchGate(context.Background(), key, "worker-B", zigBuild, nil, func(bool) {})
	if err != nil {
		t.Fatal(err)
	}
	done()
	// Lower bound only: the hold limit must have passed (a slow machine may
	// start the queued build later, never earlier).
	if took := time.Since(start); took < 150*time.Millisecond {
		t.Fatalf("queued build started after %v, before the maximum hold", took)
	}
	if st := BenchSlotOf(key); st.Holder != "" {
		t.Fatalf("slot still held: %+v", st)
	}
}

// Other conversations are never blocked.
func TestBenchSlotIsPerConversation(t *testing.T) {
	wait := time.Minute
	key := benchKey(t)
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", wait); err != nil {
		t.Fatal(err)
	}
	defer releaseBenchSlot(key, "worker-A")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done, err := benchGate(ctx, key+"-other", "worker-B", zigBuild, nil, func(bool) {})
	if err != nil {
		t.Fatal("another conversation's build was queued")
	}
	done()
}

// benchScriptProvider plays a fixed list of tool calls, then answers.
type benchScriptProvider struct {
	calls []llm.ToolCall
	n     atomic.Int32
}

func (p *benchScriptProvider) Name() string         { return "bench" }
func (p *benchScriptProvider) SupportsVision() bool { return false }
func (p *benchScriptProvider) Complete(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	ch := make(chan llm.Delta, 4)
	i := int(p.n.Add(1)) - 1
	go func() {
		defer close(ch)
		if i < len(p.calls) {
			c := p.calls[i]
			c.ID = fmt.Sprintf("call-%d", i)
			ch <- llm.Delta{ToolCall: &c, FinishReason: "tool_calls"}
			return
		}
		ch <- llm.Delta{Content: "done"}
		ch <- llm.Delta{FinishReason: "stop", Usage: &llm.Usage{Input: 1, Output: 1, Total: 2}}
	}()
	return ch, nil
}

func benchWorkerFixture(t *testing.T, provider llm.Provider, build func(context.Context) tools.Result) *AgentTool {
	t.Helper()
	reg := NewSubAgentRegistry()
	reg.MustRegister(SubAgent{Name: "general", Description: "g", MaxSteps: 6})
	base := newTestBaseRegistry()
	base.MustRegister(BenchSlotTool{}.Spec())
	base.MustRegister(tools.Tool{Name: "ctx_execute", Description: "run", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) { return build(ctx), nil }})
	factory := func(cfg LoopConfig) (*Loop, error) {
		return NewLoop(LoopConfig{Provider: provider, Registry: cfg.Registry, MaxSteps: 6})
	}
	at, err := NewAgentTool(reg, nil, base, provider, nil, factory)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// The slot goes when the holder's run ends, also when it is stopped mid-run.
func TestBenchSlotReleasedWhenTheHolderStops(t *testing.T) {
	hang := make(chan struct{})
	prov := &benchScriptProvider{calls: []llm.ToolCall{
		{Name: "bench_slot", Arguments: `{"action":"acquire"}`},
		{Name: "ctx_execute", Arguments: `{"command":["python","bench_fps.py"]}`},
	}}
	at := benchWorkerFixture(t, prov, func(ctx context.Context) tools.Result {
		close(hang)
		<-ctx.Done()
		return tools.Result{Text: "stopped"}
	})
	key := fmt.Sprintf("registry:%p", at.Workers)
	res := make(chan struct{})
	go func() {
		_, _ = at.execute(context.Background(), json.RawMessage(`{"agent":"general","prompt":"measure"}`))
		close(res)
	}()
	select {
	case <-hang:
	case <-time.After(5 * time.Second):
		t.Fatal("benchmark never started")
	}
	if st := BenchSlotOf(key); st.Holder != "worker-1" {
		t.Fatalf("holder during the benchmark = %+v", st)
	}
	w, _ := at.Workers.Get("worker-1")
	w.Stop()
	select {
	case <-res:
	case <-time.After(5 * time.Second):
		t.Fatal("stopped worker did not end")
	}
	if st := BenchSlotOf(key); st.Holder != "" {
		t.Fatalf("slot kept after the holder stopped: %+v", st)
	}
}

// A worker whose build waits in the queue is not stalled for the watchdog.
func TestWatchdogIgnoresBenchQueueWait(t *testing.T) {
	oldTick := workerWatchdogTick
	oldIdle, oldAbs := WorkerLimits()
	workerWatchdogTick = 20 * time.Millisecond
	SetWorkerLimits(300*time.Millisecond, time.Hour)
	defer func() { workerWatchdogTick = oldTick; SetWorkerLimits(oldIdle, oldAbs) }()
	prov := &benchScriptProvider{calls: []llm.ToolCall{{Name: "ctx_execute", Arguments: `{"command":["zig","build"]}`}}}
	var built atomic.Bool
	at := benchWorkerFixture(t, prov, func(context.Context) tools.Result { built.Store(true); return tools.Result{Text: "ok"} })
	key := fmt.Sprintf("registry:%p", at.Workers)
	if _, err := acquireBenchSlot(context.Background(), key, "worker-other", time.Minute); err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(time.Second); releaseBenchSlot(key, "worker-other") }() // 3x the idle limit
	res, _ := at.execute(context.Background(), json.RawMessage(`{"agent":"general","prompt":"build"}`))
	text := res.Text
	if res.Err != nil {
		text += res.Err.Error()
	}
	if strings.Contains(text, "no progress") || !built.Load() {
		t.Fatalf("queued worker was stopped or never built: %q", text)
	}
}

// Heavy commands are matched by whole tokens, not substrings, and never
// "go run"; the model's heavy flag decides where present.
func TestHeavyCommandTokensNotSubstrings(t *testing.T) {
	for _, args := range []string{
		`{"command":["cat","docs/workbench.md"]}`,
		`{"command":["go","run","./cmd/tool"]}`,
		`{"command":["grep","-r","benchmarks","notes"]}`,
		`{"command":["python","scripts/rebench_report.py"]}`,
	} {
		if heavyToolCall(benchCall("ctx_execute", args)) {
			t.Errorf("heavy by substring: %s", args)
		}
	}
	for _, args := range []string{
		`{"command":["cargo","bench"]}`,
		`{"command":["./bench.sh"]}`,
		`{"command":["npm","run","build"]}`,
		`{"command":["cat","x"],"heavy":true}`,
	} {
		if !heavyToolCall(benchCall("ctx_execute", args)) {
			t.Errorf("not heavy: %s", args)
		}
	}
}

// The hold is idle-based: the slot frees bench_slot_idle_minutes after the
// holder's last heavy command ended, not after a fixed wall-clock hold; while
// a heavy command of the holder runs it is never released.
func TestBenchSlotIdleRelease(t *testing.T) {
	withLimits(t, config.TomlConfig{BenchSlotIdleMinutes: 2})
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	saved := benchNow
	benchNow = func() time.Time { return now }
	t.Cleanup(func() { benchNow = saved })
	key := benchKey(t)
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", 0); err != nil {
		t.Fatal(err)
	}
	done, _ := benchGate(context.Background(), key, "worker-A", zigBuild, nil, func(bool) {})
	now = now.Add(30 * time.Minute) // a long benchmark: still held
	if st := BenchSlotOf(key); st.Holder != "worker-A" {
		t.Fatalf("released while the holder's command ran: %+v", st)
	}
	done()
	now = now.Add(time.Minute)
	if st := BenchSlotOf(key); st.Holder != "worker-A" {
		t.Fatal("released before the idle time")
	}
	now = now.Add(90 * time.Second)
	if st := BenchSlotOf(key); st.Holder != "" {
		t.Fatalf("an idle holder kept the slot: %+v", st)
	}
}

// A waiter is never blocked for long: acquire with wait_seconds 0 and a
// queued heavy command past bench_slot_wait_minutes return the queue
// position and the expected wait as facts.
func TestBenchSlotWaitersGetFactsAndReturn(t *testing.T) {
	key := benchKey(t)
	if _, err := acquireBenchSlot(context.Background(), key, "worker-A", 0); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := acquireBenchSlot(context.Background(), key, "worker-C", 0)
	if err == nil || !strings.Contains(err.Error(), "queue position 1 of 1") || !strings.Contains(err.Error(), "held by worker-A") || time.Since(start) > time.Second {
		t.Fatalf("non-waiting acquire: %v after %v", err, time.Since(start))
	}
	withLimits(t, config.TomlConfig{BenchSlotWaitMinutes: 1})
	saved := benchWaitLimitOverride
	benchWaitLimitOverride = 100 * time.Millisecond
	t.Cleanup(func() { benchWaitLimitOverride = saved })
	_, err = benchGate(context.Background(), key, "worker-B", zigBuild, nil, func(bool) {})
	if err == nil || !strings.Contains(err.Error(), "not started: the bench slot is held by worker-A") || !strings.Contains(err.Error(), "expected wait") {
		t.Fatalf("queued heavy command: %v", err)
	}
}
