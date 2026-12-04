package agent

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// Resuming a worker that ended with an error, in an automatic turn (no user
// message). Up to 1.0.49 an automatic turn refused every "failed" worker
// ("an automatic turn does not retry it"), also one whose stream was cut by
// the server (worker-612: "stream error ... INTERNAL_ERROR"), which is no
// failure of the task at all. A flat refusal is not the coordinator's
// decision either: the code gives the facts - why the worker ended
// (worker_end_cause.go: a broken connection, a server error, a lost network,
// or the task itself) and how many automatic resumes it already had - and
// the coordinator decides. The only rule left is a cap against endless
// loops: at most auto_resume_failed_per_day automatic resumes per worker per
// day (default 2, a setting). A worker the user stopped is still never
// restarted by an automatic turn: that was the user's own decision.

// autoCounts counts automatic resumes when the conversation has no store
// (the store keeps them across restarts when present).
var autoCounts = struct {
	sync.Mutex
	n map[string]int
}{n: map[string]int{}}

// autoResumePeeker is the optional read-only side of AutoResumeStore.
type autoResumePeeker interface {
	PeekAutoResume(ctx context.Context, sessionID, workerID, window string) (int, error)
}

// failedResumeLimit is the setting auto_resume_failed_per_day.
func failedResumeLimit() int { return limitValue("auto_resume_failed_per_day") }

// failedResumeWindow is today's counting window of failed-worker resumes.
func failedResumeWindow() string { return "failed:" + autoResumeNow().Format("2006-01-02") }

// takeAutoCount records one automatic resume of target in window when it had
// fewer than limit, and returns the count.
func (l *Loop) takeAutoCount(target, window string, limit int) (int, bool, error) {
	if store, sid := l.autoResumeStore, sessionIDOf(l); store != nil && sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return store.TakeAutoResume(ctx, sid, target, window, limit)
	}
	key := l.autoCountKey(target, window)
	autoCounts.Lock()
	defer autoCounts.Unlock()
	if autoCounts.n[key] >= limit {
		return autoCounts.n[key], false, nil
	}
	autoCounts.n[key]++
	return autoCounts.n[key], true, nil
}

// peekAutoCount is target's count in window (nothing recorded).
func (l *Loop) peekAutoCount(target, window string) int {
	if store, sid := l.autoResumeStore, sessionIDOf(l); store != nil && sid != "" {
		peeker, ok := store.(autoResumePeeker)
		if !ok {
			return 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		n, _ := peeker.PeekAutoResume(ctx, sid, target, window)
		return n
	}
	autoCounts.Lock()
	defer autoCounts.Unlock()
	return autoCounts.n[l.autoCountKey(target, window)]
}

// autoCountKey names a count kept in memory: per conversation, or per loop
// when the conversation is not saved (two unsaved conversations never share
// a count).
func (l *Loop) autoCountKey(target, window string) string {
	owner := sessionIDOf(l)
	if owner == "" {
		owner = fmt.Sprintf("loop:%p", l)
	}
	return owner + "|" + target + "|" + window
}

// failedResumeRefusal decides an automatic turn's resume of a worker that
// ended "failed": "" allows it (and records it, with a notice in the chat),
// else the refusal with the facts.
func (l *Loop) failedResumeRefusal(target, lastError, cause string) string {
	if cause == EndCauseStopped {
		return fmt.Sprintf("refused: this is an automatic turn without a user message, and %s was stopped on request; an automatic turn never restarts it. "+
			"Report it; the user decides with the Resume button or by naming the worker.", target)
	}
	limit := failedResumeLimit()
	count, ok, err := l.takeAutoCount(target, failedResumeWindow(), limit)
	if err != nil {
		return fmt.Sprintf("refused: the automatic resume of %s could not be recorded (%v); let the user resume it.", target, err)
	}
	why := endCauseText(cause)
	if !ok {
		return fmt.Sprintf("refused: %s ended because %s, and automatic turns already resumed it %d times today (limit %d per worker per day, setting auto_resume_failed_per_day). "+
			"Last error: %s. Report it to the user with what it finished; the user decides with the Resume button or by naming the worker.",
			target, why, count, limit, statusClip(lastError, 200))
	}
	text := fmt.Sprintf("auto-resume: %s resumed by the coordinator after it ended because %s, %d/%d today", target, why, count, limit)
	log.Printf("%s (session %s)", text, sessionIDOf(l))
	l.persistNotify(text)
	return ""
}

// endedWorkersWakeFacts lists, for an automatic turn, the workers of this
// conversation that ended without finishing (failed or interrupted): why,
// and how many automatic resumes each has left today. Request-only.
func (l *Loop) endedWorkersWakeFacts() string {
	if l.workerStatusSource == nil {
		return ""
	}
	limit := failedResumeLimit()
	window := failedResumeWindow()
	var lines []string
	for _, s := range l.workerStatusSource() {
		if s.Status != "failed" && s.Status != WorkerStatusInterrupted {
			continue
		}
		lastError := s.LastError
		if lastError == "" && l.workerStatusLookup != nil {
			_, lastError = l.workerStatusLookup(context.Background(), s.ID)
		}
		cause := s.EndCause
		if cause == "" || s.Status == WorkerStatusInterrupted {
			cause = workerEndCauseFromText(s.Status, lastError)
		}
		line := fmt.Sprintf("- %s (%s): ended because %s", s.ID, s.Status, endCauseText(cause))
		switch {
		case cause == EndCauseStopped:
			line += "; never resumed by an automatic turn"
		case s.Status == "failed":
			line += fmt.Sprintf("; automatic resumes today %d of %d (auto_resume_failed_per_day)", l.peekAutoCount(s.ID, window), limit)
		}
		if e := strings.TrimSpace(lastError); e != "" {
			line += "; last error: " + statusClip(e, 160)
		}
		lines = append(lines, line)
		if len(lines) == statusTurnMaxWorkers {
			break
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\nWorkers that ended without finishing (facts for your decision; resume with send_message only when it serves the user's goal, " +
		"a task failure usually needs a changed approach rather than the same attempt):\n" + strings.Join(lines, "\n")
}
