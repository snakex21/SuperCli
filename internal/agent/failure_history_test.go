package agent

import (
	"strings"
	"testing"
	"time"
)

// A flaky test returns different output each time: never refused, however
// often it is retried (the third identical call was refused before).
func TestIdenticalFailureGate_FlakyOutputIsRetryable(t *testing.T) {
	var g identicalFailureGate
	args := `{"command":["go","test","./..."]}`
	for i, out := range []string{"FAIL TestA (0.31s)", "FAIL TestB (0.12s)", "FAIL TestA (0.29s)", "FAIL TestC (0.40s)"} {
		g.recordFailure("ctx_execute", args, out)
		if g.shouldBlock("ctx_execute", args) {
			t.Fatalf("retry %d of a flaky test refused", i+1)
		}
	}
	if n := g.historyNote("ctx_execute", args); !strings.Contains(n, "failed 4 times") || !strings.Contains(n, "the last two outputs differ") {
		t.Fatalf("history = %q", n)
	}
}

// Identical call, identical output, nothing changed and no time passed: the
// next one is certain to repeat itself and is refused. After a quiet minute
// (time-dependent state) or a file change it may run again.
func TestIdenticalFailureGate_BlocksOnlyCertainRepeats(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	saved := failureNow
	failureNow = func() time.Time { return now }
	t.Cleanup(func() { failureNow = saved })
	var g identicalFailureGate
	args := `{"path":"a.go","changes":[{"old":"x","new":"y"}]}`
	g.recordFailure("patch_file", args, "old text not found")
	g.recordFailure("patch_file", args, "old text not found")
	if !g.shouldBlock("patch_file", args) {
		t.Fatal("a certain repeat was not refused")
	}
	if n := g.historyNote("patch_file", args); !strings.Contains(n, "the last 2 outputs were identical") {
		t.Fatalf("history = %q", n)
	}
	now = now.Add(2 * time.Minute)
	if g.shouldBlock("patch_file", args) {
		t.Fatal("refused after a quiet period")
	}
	now = now.Add(-2 * time.Minute)
	g.workspaceChanged()
	if g.shouldBlock("patch_file", args) {
		t.Fatal("refused after a file change")
	}
}
