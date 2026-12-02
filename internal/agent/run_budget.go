package agent

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Run budgets (user report: worker-592 did a long, healthy integration, hit
// the old fixed 300-steps-per-turn cap, was shown as failed and the
// automatic turn refused to resume it).
//
// There is no fixed step count that stops work any more. A run ends when
// its task is done, when the user or coordinator stops it, or when the loop
// detectors find that it genuinely is not progressing (loop_window.go,
// loop_reflect.go). The user may set an optional budget per worker run -
// steps (task_max_steps), tokens (task_max_tokens) or minutes
// (task_max_minutes); all are off by default. Reaching a budget is not a
// failure: the worker is paused ("paused", shown neutrally as "paused -
// budget") and can be continued, also by an automatic turn
// (interrupted_resume.go).
//
// HardStepBackstop is only a crash-safety backstop against a runaway that
// every detector missed; normal work never reaches it. It is treated like a
// budget (neutral, resumable).

// HardStepBackstop is the internal per-run step backstop.
const HardStepBackstop = 10_000

// BudgetError ends a run that reached a budget.
type BudgetError struct {
	// Kind is "steps", "tokens" or "time".
	Kind string
	// Limit is the budget: steps, tokens or minutes.
	Limit int64
	// Backstop: the internal step backstop, not a user budget.
	Backstop bool
}

func (e *BudgetError) Error() string {
	switch {
	case e.Backstop:
		return fmt.Sprintf("agent: paused at the internal safety backstop of %d steps in one turn (not a failure). "+
			"The work so far is kept in this conversation and can be continued", e.Limit)
	case e.Kind == "tokens":
		return fmt.Sprintf("agent: paused at the token budget of %d tokens (task_max_tokens; not a failure). "+
			"The work so far is kept in this conversation and can be continued", e.Limit)
	case e.Kind == "time":
		return fmt.Sprintf("agent: paused at the time budget of %d minutes (task_max_minutes; not a failure). "+
			"The work so far is kept in this conversation and can be continued", e.Limit)
	default:
		return fmt.Sprintf("agent: paused at the step budget of %d steps in one turn (max_steps / task_max_steps; not a failure). "+
			"The work so far is kept in this conversation and can be continued", e.Limit)
	}
}

// AsBudget reports whether err ended a run at a budget.
func AsBudget(err error) (*BudgetError, bool) {
	var be *BudgetError
	if errors.As(err, &be) && be != nil {
		return be, true
	}
	return nil, false
}

// stepBudgetError is the error of a run that used all its steps.
func stepBudgetError(limit int) *BudgetError {
	return &BudgetError{Kind: "steps", Limit: int64(limit), Backstop: limit >= HardStepBackstop}
}

var runTimeBudget struct {
	sync.RWMutex
	d time.Duration
}

// SetWorkerTimeBudget applies task_max_minutes (<= 0 = off).
func SetWorkerTimeBudget(d time.Duration) {
	runTimeBudget.Lock()
	runTimeBudget.d = max(d, 0)
	runTimeBudget.Unlock()
}

// WorkerTimeBudget returns the per-run time budget (0 = off).
func WorkerTimeBudget() time.Duration {
	runTimeBudget.RLock()
	defer runTimeBudget.RUnlock()
	return runTimeBudget.d
}

// pausedWorkerReport is the report of a worker paused at a budget: what it
// wrote last plus how to continue it.
func pausedWorkerReport(id, text string, be *BudgetError) string {
	note := fmt.Sprintf("[%s paused: %s. Continue it with send_message to %s.]", id, strings.TrimPrefix(be.Error(), "agent: "), id)
	if strings.TrimSpace(text) == "" {
		return note
	}
	return text + "\n\n" + note
}
