package agent

import (
	"fmt"
	"strings"
	"testing"

	"supercli/internal/llm"
	"supercli/internal/system/config"
)

// withLimits installs work-limit settings for one test.
func withLimits(t *testing.T, tc config.TomlConfig) {
	t.Helper()
	ApplyLimits(tc)
	t.Cleanup(func() { ApplyLimits(config.TomlConfig{}) })
}

// observeStep feeds one tool call with its result into the window.
func observeStep(w *loopWindow, name, args, result string, failed bool, mutations int64) {
	call := llm.ToolCall{ID: fmt.Sprintf("c%d", w.observed), Name: name, Arguments: args}
	w.observe([]llm.ToolCall{call}, []callOutcome{{failed: failed}}, map[string]string{call.ID: result}, mutations)
}

// loop_window_steps is a setting: a window of 10 identical steps is a loop
// at 10 (the fixed window waited for 30).
func TestLoopWindowSizeIsASetting(t *testing.T) {
	withLimits(t, config.TomlConfig{LoopWindowSteps: 10})
	var w loopWindow
	for i := 0; i < 10; i++ {
		observeStep(&w, "read_lines", `{"path":"a.go"}`, "same", false, 0)
	}
	if v := w.verdict(); !strings.Contains(v, "the last 10 steps repeated") {
		t.Fatalf("verdict = %q", v)
	}
}

// A long run widens the window to a tenth of its steps: after 400 varied
// steps, 30 identical ones are not yet a loop; 40 are.
func TestLoopWindowScalesWithTheRun(t *testing.T) {
	withLimits(t, config.TomlConfig{})
	var w loopWindow
	for i := 0; i < 370; i++ {
		observeStep(&w, "read_lines", fmt.Sprintf(`{"path":"f%d.go"}`, i), fmt.Sprintf("body %d", i), false, 0)
	}
	for i := 0; i < 30; i++ {
		observeStep(&w, "read_lines", `{"path":"a.go"}`, "same", false, 0)
	}
	if v := w.verdict(); v != "" {
		t.Fatalf("30 repeats after 370 varied steps called a loop: %q", v)
	}
	for i := 0; i < 10; i++ {
		observeStep(&w, "read_lines", `{"path":"a.go"}`, "same", false, 0)
	}
	if v := w.verdict(); !strings.Contains(v, "the last 41 steps repeated") && !strings.Contains(v, "the last 40 steps repeated") {
		t.Fatalf("verdict after 40 repeats = %q", v)
	}
}

// loop_error_share_percent and loop_window_distinct are settings too.
func TestLoopWindowErrorShareAndDistinctAreSettings(t *testing.T) {
	failing := func(w *loopWindow, n int) {
		for i := 0; i < n; i++ {
			if i%10 < 6 {
				observeStep(w, "ctx_execute", fmt.Sprintf(`{"command":["go","test","./p%d"]}`, i), "exit 1: undefined: Foo", true, 0)
			} else {
				observeStep(w, "read_lines", fmt.Sprintf(`{"path":"f%d.go"}`, i), fmt.Sprintf("body %d", i), false, 0)
			}
		}
	}
	withLimits(t, config.TomlConfig{LoopErrorSharePercent: 80})
	var w loopWindow
	failing(&w, 30)
	if v := w.verdict(); v != "" {
		t.Fatalf("60%% same error with an 80%% setting called a loop: %q", v)
	}
	withLimits(t, config.TomlConfig{})
	var d loopWindow
	failing(&d, 30)
	if v := d.verdict(); !strings.Contains(v, "the same error repeated 18 times") {
		t.Fatalf("default 50%%: verdict = %q", v)
	}
	withLimits(t, config.TomlConfig{LoopWindowDistinct: 3})
	var three loopWindow
	for i := 0; i < 30; i++ {
		observeStep(&three, "read_lines", fmt.Sprintf(`{"path":"f%d.go"}`, i%3), "x", false, 0)
	}
	if v := three.verdict(); !strings.Contains(v, "same 3 tool call(s)") {
		t.Fatalf("3 distinct calls with loop_window_distinct=3: %q", v)
	}
}
