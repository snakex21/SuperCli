package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/childproc"
	"supercli/internal/tools"
)

// buildScriptProvider calls the "slow_build" tool once, then answers.
type buildScriptProvider struct {
	calls atomic.Int32
	args  string // the slow_build arguments ({} when empty)
}

func (p *buildScriptProvider) Name() string         { return "build" }
func (p *buildScriptProvider) SupportsVision() bool { return false }
func (p *buildScriptProvider) Complete(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	ch := make(chan llm.Delta, 4)
	n := p.calls.Add(1)
	go func() {
		defer close(ch)
		if n == 1 {
			args := p.args
			if args == "" {
				args = "{}"
			}
			ch <- llm.Delta{ToolCall: &llm.ToolCall{ID: "b1", Name: "slow_build", Arguments: args}, FinishReason: "tool_calls"}
			return
		}
		ch <- llm.Delta{Content: "built"}
		ch <- llm.Delta{FinishReason: "stop", Usage: &llm.Usage{Input: 1, Output: 1, Total: 2}}
	}()
	return ch, nil
}

func watchdogFixture(t *testing.T, provider llm.Provider, build func(context.Context) tools.Result) *AgentTool {
	t.Helper()
	oldTick := workerWatchdogTick
	oldIdle, oldAbs := WorkerLimits()
	workerWatchdogTick = 20 * time.Millisecond
	SetWorkerLimits(300*time.Millisecond, time.Hour)
	t.Cleanup(func() { workerWatchdogTick = oldTick; SetWorkerLimits(oldIdle, oldAbs) })
	reg := NewSubAgentRegistry()
	reg.MustRegister(SubAgent{Name: "general", Description: "g", MaxSteps: 4})
	base := newTestBaseRegistry()
	base.MustRegister(tools.Tool{Name: "slow_build", Description: "build", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) { return build(ctx), nil }})
	factory := func(cfg LoopConfig) (*Loop, error) {
		return NewLoop(LoopConfig{Provider: provider, Registry: cfg.Registry, MaxSteps: 4})
	}
	at, err := NewAgentTool(reg, nil, base, provider, nil, factory)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func runWatchdogFixture(t *testing.T, at *AgentTool) string {
	t.Helper()
	res, _ := at.execute(context.Background(), json.RawMessage(`{"agent":"general","prompt":"build it"}`))
	text := res.Text
	if res.Err != nil {
		text += " ERR " + res.Err.Error()
	}
	return text
}

// A stuck worker (its model call never answers) is stopped after the
// no-progress limit, with a message that says so.
func TestWorkerWatchdogStopsAStuckWorker(t *testing.T) {
	at := watchdogFixture(t, &stubReplyProvider{name: "stuck", reply: "never", delay: 20 * time.Second}, nil)
	start := time.Now()
	text := runWatchdogFixture(t, at)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("stuck worker ran %v", took)
	}
	if !strings.Contains(text, "SuperCli stopped this worker: no progress for") {
		t.Fatalf("watchdog stop not named: %q", text)
	}
	if strings.Contains(text, "time limit") {
		t.Fatalf("a watchdog stop read as the run limit: %q", text)
	}
}

// A long build that keeps printing output runs past the no-progress limit.
func TestWorkerWatchdogKeepsABuildWithOutput(t *testing.T) {
	at := watchdogFixture(t, &buildScriptProvider{}, func(ctx context.Context) tools.Result {
		for i := 0; i < 18; i++ { // 900 ms, three times the limit
			time.Sleep(50 * time.Millisecond)
			tools.ReportToolProgress(ctx, tools.ToolProgress{Message: "compiling"})
		}
		return tools.Result{Text: "BUILD OK"}
	})
	if text := runWatchdogFixture(t, at); !strings.Contains(text, "built") || strings.Contains(text, "no progress") {
		t.Fatalf("a build with output was stopped: %q", text)
	}
}

// A silent build whose processes use CPU is progress too.
func TestWorkerWatchdogKeepsASilentBusyBuild(t *testing.T) {
	var cpu atomic.Int64
	old := childActivity
	childActivity = func(*childproc.Tracker) (childproc.DescendantActivity, bool) {
		return childproc.DescendantActivity{CPU: time.Duration(cpu.Load()), Count: 1}, true
	}
	t.Cleanup(func() { childActivity = old })
	at := watchdogFixture(t, &buildScriptProvider{}, func(ctx context.Context) tools.Result {
		for i := 0; i < 18; i++ {
			time.Sleep(50 * time.Millisecond)
			cpu.Add(int64(time.Millisecond))
		}
		return tools.Result{Text: "BUILD OK"}
	})
	if text := runWatchdogFixture(t, at); !strings.Contains(text, "built") {
		t.Fatalf("a busy silent build was stopped: %q", text)
	}
	// The same silent command with idle processes is a stall.
	at = watchdogFixture(t, &buildScriptProvider{}, func(ctx context.Context) tools.Result {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
		return tools.Result{Text: "late"}
	})
	if text := runWatchdogFixture(t, at); !strings.Contains(text, "no progress for") {
		t.Fatalf("an idle command was not stopped: %q", text)
	}
}
