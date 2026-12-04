package agent

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"sync"
	"time"
)

// Resuming a worker after an external interruption (user report: after the
// PC was shut down, the coordinator's automatic turn was refused to resume
// worker-526, whose work the user had already ordered).
//
// An automatic turn (no user message) may resume a worker that was
// interrupted from outside - its process went away because the PC shut
// down, SuperCli crashed or was closed - and so never finished the task the
// user ordered. The "interrupted" state is saved with the worker, so it
// survives a restart. A worker stopped by a network that stayed away is
// resumable too, within auto_resume_failed_per_day (failed_resume.go), like
// a worker that ended with an error. Never resumed by an automatic turn:
// workers the user stopped.
//
// At most MaxInterruptedResumes automatic resumes per worker per
// interruption (the same reason text on the same day), so a worker whose
// resume keeps crashing the app cannot loop.

// MaxInterruptedResumes caps automatic resumes after one interruption.
const MaxInterruptedResumes = 2

// interruptedResumes counts automatic resumes when the conversation has no
// grant store (the store keeps them across restarts when present).
var interruptedResumes = struct {
	sync.Mutex
	n map[string]int
}{n: map[string]int{}}

// interruptedExternally: interrupted because its runner disappeared (a
// network stop is counted per day instead, see interruptedResumeRefusal).
func interruptedExternally(status, lastError string) bool {
	return status == WorkerStatusInterrupted && autoResumeReason(status, lastError) == "restart"
}

// interruptedResumeRefusal decides an automatic turn's resume of an
// externally interrupted worker: "" allows it (and records it), else the
// refusal. handled is false for any other worker.
//
// A worker paused at a budget or the internal step backstop (run_budget.go)
// is resumable the same way, within the same cap: it has not finished the
// task the user ordered either.
func (l *Loop) interruptedResumeRefusal(target, status, lastError string) (string, bool) {
	paused := workerPaused(status)
	if status == WorkerStatusInterrupted && autoResumeReason(status, lastError) == "network" {
		// The network stayed away for the whole network wait: external, not
		// a failure. Counted per day (auto_resume_failed_per_day), not per
		// interruption: each stop's text differs, and a network that stays
		// away must not be retried without end.
		return l.failedResumeRefusal(target, lastError, EndCauseNetwork), true
	}
	if !paused && !interruptedExternally(status, lastError) {
		return "", false
	}
	now := autoResumeNow()
	sum := sha256.Sum256([]byte(lastError))
	kind := "interrupted"
	if paused {
		kind = "budget"
	}
	window := fmt.Sprintf("%s:%s:%x", kind, now.Format("2006-01-02"), sum[:4])
	limit := MaxInterruptedResumes
	loop := status == WorkerStatusPausedLoop
	if loop {
		// Per progress mark: the coordinator and the worker must not
		// ping-pong while nothing changes, but a worker that changed files
		// or found new evidence since its last pause starts a fresh count
		// (loop_escalation.go).
		window, limit = "loop", maxLoopResumes()
		if mark := l.workerLoopMark(target); mark != "" {
			window = "loop:" + mark
		}
	}
	var count int
	ok := true
	if store, sid := l.autoResumeStore, sessionIDOf(l); store != nil && sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var err error
		count, ok, err = store.TakeAutoResume(ctx, sid, target, window, limit)
		if err != nil {
			return fmt.Sprintf("refused: the automatic resume of %s could not be recorded (%v); let the user resume it.", target, err), true
		}
	} else {
		key := sessionIDOf(l) + "|" + target + "|" + window
		interruptedResumes.Lock()
		if interruptedResumes.n[key] >= limit {
			ok = false
		} else {
			interruptedResumes.n[key]++
		}
		count = interruptedResumes.n[key]
		interruptedResumes.Unlock()
	}
	if !ok && loop {
		return fmt.Sprintf("refused: %s was already resumed automatically %d times after suspected loops with no file change or new evidence in between (limit %d, setting loop_escalation_resumes). "+
			"Do not resume it again in an automatic turn: report to the user what repeated and what it finished; stop it with task_stop if it is no use. "+
			"The user decides with the Resume button or by naming the worker.", target, limit, limit), true
	}
	if !ok && paused {
		return fmt.Sprintf("refused: %s was already resumed automatically %d times after this budget pause (limit %d). "+
			"Report how far it got; the user decides with the Resume button or by naming the worker.", target, MaxInterruptedResumes, MaxInterruptedResumes), true
	}
	if !ok {
		return fmt.Sprintf("refused: %s was already resumed automatically %d times after this interruption (limit %d); it may be crashing. "+
			"Report it; the user decides with the Resume button or by naming the worker.", target, MaxInterruptedResumes, MaxInterruptedResumes), true
	}
	text := fmt.Sprintf("auto-resume: %s resumed automatically after an interruption (the app or the computer stopped while it worked), %d/%d", target, count, MaxInterruptedResumes)
	if paused {
		text = fmt.Sprintf("auto-resume: %s resumed automatically after pausing at its budget, %d/%d", target, count, MaxInterruptedResumes)
	}
	if loop {
		text = fmt.Sprintf("auto-resume: %s resumed by the coordinator after a suspected loop, %d/%d", target, count, limit)
	}
	log.Printf("%s (session %s)", text, sessionIDOf(l))
	l.persistNotify(text)
	return "", true
}

// workerLoopMark is a worker's progress mark at its last loop pause.
func (l *Loop) workerLoopMark(id string) string {
	if l.workerStatusSource == nil {
		return ""
	}
	for _, s := range l.workerStatusSource() {
		if s.ID == id {
			return s.LoopMark
		}
	}
	return ""
}
