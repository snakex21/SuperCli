//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"supercli/internal/system/childproc"
	"supercli/internal/tools"
)

// Worker A hangs while worker B builds at full CPU: only the processes a
// worker started count for its watchdog, so A is stopped after the limit and
// B finishes (before, any child of the app kept every worker alive).
func TestWorkerWatchdogCountsOnlyItsOwnProcesses(t *testing.T) {
	oldTick := workerWatchdogTick
	oldIdle, oldAbs := WorkerLimits()
	workerWatchdogTick = 50 * time.Millisecond
	SetWorkerLimits(1500*time.Millisecond, time.Hour)
	t.Cleanup(func() { workerWatchdogTick = oldTick; SetWorkerLimits(oldIdle, oldAbs) })

	reg := NewSubAgentRegistry()
	reg.MustRegister(SubAgent{Name: "general", Description: "g", MaxSteps: 4})
	base := newTestBaseRegistry()
	base.MustRegister(tools.Tool{Name: "slow_build", Description: "build", Schema: `{"type":"object","properties":{"busy":{"type":"boolean"}}}`,
		Fn: func(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
			var a struct{ Busy bool }
			_ = json.Unmarshal(raw, &a)
			if !a.Busy { // hung: waits on nothing, uses no CPU
				<-ctx.Done()
				return tools.Result{Text: "late"}, nil
			}
			cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-Command",
				"$end=(Get-Date).AddSeconds(5); $x=0; while((Get-Date) -lt $end){$x++}")
			if err := cmd.Start(); err != nil {
				return tools.Result{Text: "BUILD SKIPPED"}, nil
			}
			childproc.Track(ctx, cmd)
			_ = cmd.Wait()
			return tools.Result{Text: "BUILD OK"}, nil
		}})
	run := func(busy bool) string {
		prov := &buildScriptProvider{}
		if busy {
			prov.args = `{"busy":true}`
		}
		factory := func(cfg LoopConfig) (*Loop, error) {
			return NewLoop(LoopConfig{Provider: prov, Registry: cfg.Registry, MaxSteps: 4})
		}
		at, err := NewAgentTool(reg, nil, base, prov, nil, factory)
		if err != nil {
			t.Fatal(err)
		}
		return runWatchdogFixture(t, at)
	}
	var wg sync.WaitGroup
	var hung, busy string
	var hungTook time.Duration
	wg.Add(2)
	go func() { defer wg.Done(); busy = run(true) }()
	go func() {
		defer wg.Done()
		start := time.Now()
		hung = run(false)
		hungTook = time.Since(start)
	}()
	wg.Wait()
	if !strings.Contains(hung, "no progress for") || hungTook > 4*time.Second {
		t.Fatalf("hung worker A: %q after %v (B's build kept it alive?)", hung, hungTook)
	}
	if strings.Contains(busy, "BUILD SKIPPED") {
		t.Skip("no powershell")
	}
	if !strings.Contains(busy, "built") || strings.Contains(busy, "no progress") {
		t.Fatalf("busy worker B was stopped: %q", busy)
	}
}
