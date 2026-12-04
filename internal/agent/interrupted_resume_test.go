package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

const restartReason = "runner ended without a final report (app closed or crashed); resume to continue"

// User report: the PC was shut down while worker-526 did work the user had
// ordered; the next automatic turn was refused to resume it. An automatic
// turn may now resume a worker interrupted from outside - without the
// auto-resume setting or grant - at most twice per interruption.
func TestAutomaticTurnResumesExternallyInterruptedWorker(t *testing.T) {
	workers := map[string][2]string{
		"worker-526": {WorkerStatusInterrupted, restartReason},
		"worker-2":   {WorkerStatusInterrupted, "network stop: no connection to the model for 10m0s; the work is kept and can be resumed"},
		"worker-3":   {"stopped", "worker worker-3 stopped by request"},
		"worker-4":   {"done", ""},
		"worker-5":   {"failed", "tests failed: 3 assertions"},
	}
	l, _, _ := autoResumeLoop(t, workers)
	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	old := autoResumeNow
	autoResumeNow = func() time.Time { return day }
	defer func() { autoResumeNow = old }()
	ext := make(chan Event, 16)
	l.SetExternalSink(ext)

	for i := 1; i <= MaxInterruptedResumes; i++ {
		if r := l.wakeResumeRefusal(resumeCall("worker-526")); r != "" {
			t.Fatalf("resume %d after the interruption refused: %q", i, r)
		}
	}
	// A crash loop: a third automatic resume after the same interruption.
	if r := l.wakeResumeRefusal(resumeCall("worker-526")); !strings.Contains(r, "already resumed automatically 2 times after this interruption") {
		t.Fatalf("third resume: %q", r)
	}
	var notice string
	for len(ext) > 0 {
		if n, ok := (<-ext).(NoticeEvent); ok && notice == "" {
			notice = n.Text
		}
	}
	if !strings.Contains(notice, "worker-526 resumed automatically after an interruption") {
		t.Fatalf("no notice of the automatic resume: %q", notice)
	}
	// Still refused in an automatic turn: a worker the user stopped.
	if r := l.wakeResumeRefusal(resumeCall("worker-3")); !strings.Contains(r, "stopped by the user") {
		t.Fatalf("a worker the user stopped: %q", r)
	}
	// A task failure and a network stop are the coordinator's decision on
	// the facts, within auto_resume_failed_per_day (failed_resume.go).
	if r := l.wakeResumeRefusal(resumeCall("worker-5")); r != "" {
		t.Fatalf("a task failure: %q", r)
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-2")); r != "" {
		t.Fatalf("a network stop: %q", r)
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-4")); r != "" {
		t.Fatalf("continuing a finished worker is ordinary delegation, judged elsewhere: %q", r)
	}
	// A new interruption (another reason or another day) allows it again.
	day = day.Add(24 * time.Hour)
	if r := l.wakeResumeRefusal(resumeCall("worker-526")); r != "" {
		t.Fatalf("after a new interruption: %q", r)
	}
}

// The interrupted state is saved with the worker by the restart
// reconciliation, with a reason the gate recognises as external, so the next
// automatic turn after a restart can resume it.
func TestReconciledInterruptionIsExternal(t *testing.T) {
	store := newMemWorkerStore()
	_ = store.SaveWorker(context.Background(), WorkerRecord{SessionID: "sess-1", ID: "worker-526", Agent: "code", Description: "build the mod", Status: "running"})
	_, at := persistentCoordinator(t, store, makeScriptedProvider("ok"))
	if _, err := at.Workers.ReconcileSavedWorkers(context.Background(), "sess-1"); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := store.LoadWorker(context.Background(), "sess-1", "worker-526")
	if !interruptedExternally(rec.Status, rec.LastError) {
		t.Fatalf("saved after a restart: %q %q", rec.Status, rec.LastError)
	}
}
