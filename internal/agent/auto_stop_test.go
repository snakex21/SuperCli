package agent

import (
	"strings"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/config"
)

func autoStopLoop(alert string, at time.Time) *Loop {
	l := &Loop{wakeTurnForRun: true}
	l.workerStatusSource = func() []Snapshot {
		return []Snapshot{{ID: "worker-7", Status: "running", Alert: alert, AlertAt: at}}
	}
	return l
}

var stopSeven = llm.ToolCall{Name: "task_stop", Arguments: `{"task_id":"worker-7"}`}

// In an automatic turn a running worker may be stopped when a recent
// watchdog or loop alert supports it (it never could), at most
// auto_stop_per_day times per worker per day; without evidence it stays the
// user's decision.
func TestAutomaticTurnStopNeedsEvidenceAndACap(t *testing.T) {
	withLimits(t, config.TomlConfig{})
	autoStops.Lock()
	autoStops.n = map[string]int{}
	autoStops.Unlock()
	now := time.Now()
	if r := autoStopLoop("", time.Time{}).wakeResumeRefusal(stopSeven); !strings.Contains(r, "no recent watchdog or loop alert") {
		t.Fatalf("no evidence: %q", r)
	}
	if r := autoStopLoop("looks_hung", now.Add(-2*time.Hour)).wakeResumeRefusal(stopSeven); !strings.Contains(r, "no recent watchdog or loop alert") {
		t.Fatalf("stale evidence: %q", r)
	}
	l := autoStopLoop("looks_hung", now.Add(-time.Minute))
	if r := l.wakeResumeRefusal(stopSeven); r != "" {
		t.Fatalf("stop with a fresh hang alert refused: %q", r)
	}
	if r := l.wakeResumeRefusal(stopSeven); !strings.Contains(r, "limit 1, setting auto_stop_per_day") {
		t.Fatalf("second stop the same day: %q", r)
	}
	withLimits(t, config.TomlConfig{AutoStopPerDay: 3})
	if r := l.wakeResumeRefusal(stopSeven); r != "" {
		t.Fatalf("auto_stop_per_day=3 refused the second stop: %q", r)
	}
}

// The alert is recorded on the worker's Loop and shown in its snapshot.
func TestWorkerSnapshotCarriesTheLastAlert(t *testing.T) {
	r := NewWorkerRegistry()
	w := r.Add("code", "x", &Loop{})
	w.Loop.alert.note("loop warning")
	if s := w.Snapshot(); s.Alert != "loop warning" || s.AlertAt.IsZero() {
		t.Fatalf("snapshot alert: %+v", s)
	}
}
