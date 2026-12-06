package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Worker queue. When max_parallel_agents (or a per-provider cap) is reached,
// a new task or a follow-up is not refused: the worker is registered waiting
// for a free slot ("czeka na wolne miejsce"), its card says so, and the
// coordinator is told how many run and what the limit is. The worker starts
// by itself when a slot frees, oldest waiter first, or at once when a task
// waits on it (worker_autolimit.go). Stopping it while it waits ends it as
// stopped. The limit itself is "auto" by default: computed from memory, the
// running commands and recent HTTP 429s (worker_autolimit.go).

// workerSlotPoll is how often a waiting worker checks for a free slot.
var workerSlotPoll = 500 * time.Millisecond

// errStoppedWaiting ends a worker stopped while it waited for a slot.
var errStoppedWaiting = errors.New("stopped while waiting for a free worker slot")

// olderWaiterLocked reports another worker of the same provider that has
// been waiting longer (first come, first served within a provider; waiters
// of other providers never hold this one back). Caller holds mu.
func (r *WorkerRegistry) olderWaiterLocked(self *Worker, provider string) bool {
	var since time.Time
	var seq uint64
	if self != nil {
		self.stateMu.RLock()
		since, seq = self.waitingSlotSince, self.waitingSlotSeq
		self.stateMu.RUnlock()
	}
	for _, w := range r.workers {
		if w == self || !strings.EqualFold(w.provider, provider) {
			continue
		}
		w.stateMu.RLock()
		waiting, at, atSeq, status := w.waitingSlot, w.waitingSlotSince, w.waitingSlotSeq, w.Status
		w.stateMu.RUnlock()
		if !waiting || status != "created" {
			continue
		}
		// The queue order decides; the time only for a waiter without one.
		older := at.Before(since)
		if seq != 0 && atSeq != 0 {
			older = atSeq < seq
		}
		if self == nil || since.IsZero() || older {
			return true
		}
	}
	return false
}

// waitingForSlot reports whether the worker waits for a free slot.
func (w *Worker) waitingForSlot() bool {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return w.waitingSlot
}

// queueFacts is "3 running, limit 3 (max_parallel_agents)" for w's scope.
func (r *WorkerRegistry) queueFacts(w *Worker) (running, limit int, setting string) {
	running, limit, setting, _ = r.queueFactsAuto(w)
	return running, limit, setting
}

func (r *WorkerRegistry) queueFactsAuto(w *Worker) (running, limit int, setting, auto string) {
	lim := r.limits()
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, running, limit, setting = r.slotFreeLocked(lim, w.provider)
	if setting == "" {
		setting = "max_parallel_agents"
	}
	return running, limit, setting, lim.autoText()
}

// WorkerQueuedNotice is the UI line of a worker that waits for a slot (the
// GUI and TUI translate it by pattern).
func WorkerQueuedNotice(id string, running, limit int) string {
	return fmt.Sprintf("%s is waiting for a free slot (%d running, limit %d)", id, running, limit)
}

// queuedFacts is the coordinator's fact line about a waiting worker.
func (r *WorkerRegistry) queuedFacts(w *Worker) string {
	running, limit, setting, auto := r.queueFactsAuto(w)
	if auto != "" {
		auto = ";" + auto
	}
	return fmt.Sprintf("%s is waiting for a free slot: %d workers running, limit %d (setting %s%s). It starts by itself when a worker finishes; nothing was refused. "+
		"Stop a worker you no longer need with task_stop to start it sooner, or stop this one.", w.ID, running, limit, setting, auto)
}

// waitForSlot blocks until w may run (then it is no longer waiting), ctx
// ends, or w is stopped. onWait hears the facts once. A caller blocked on
// w (withSlotWaiter) is recorded as waiting on it: w then starts at once.
func (r *WorkerRegistry) waitForSlot(ctx context.Context, w *Worker, onWait func(running, limit int)) error {
	if r == nil || !w.waitingForSlot() {
		return nil
	}
	if waiter := slotWaiter(ctx); waiter != "" {
		defer r.NoteWait(waiter, w.ID)()
	}
	if r.tryStart(w) {
		return nil
	}
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Stop (task_stop, the card's button) cancels the wait like a run.
	w.cancelMu.Lock()
	owned := w.cancel == nil
	if owned {
		w.cancel = cancel
	}
	w.cancelMu.Unlock()
	defer func() {
		if owned {
			w.cancelMu.Lock()
			w.cancel = nil
			w.cancelMu.Unlock()
		}
	}()
	if onWait != nil {
		running, limit, _ := r.queueFacts(w)
		onWait(running, limit)
	}
	tick := time.NewTicker(workerSlotPoll)
	defer tick.Stop()
	for {
		if r.tryStart(w) {
			return nil
		}
		select {
		case <-wctx.Done():
			w.setState(func(w *Worker) {
				w.waitingSlot, w.waitingSlotSince = false, time.Time{}
				w.Status, w.UpdatedAt = "stopped", time.Now()
				w.LastError = fmt.Sprintf("worker %s %v", w.ID, errStoppedWaiting)
			})
			r.persist(w)
			if err := ctx.Err(); err != nil {
				return err
			}
			return errStoppedWaiting
		case <-tick.C:
		}
	}
}

// tryStart starts w when a slot is free (oldest waiter first) or when a
// running node waits on it.
func (r *WorkerRegistry) tryStart(w *Worker) bool {
	lim := r.limits()
	r.mu.Lock()
	defer r.mu.Unlock()
	if chain := r.waitedOnLocked(w); chain != "" {
		if free, _, _, _ := r.slotFreeLocked(lim, w.provider); free {
			w.setState(func(w *Worker) { w.waitingSlot, w.waitingSlotSince = false, time.Time{} })
		} else {
			r.admitOverLimitLocked(w, chain, lim)
		}
		return true
	}
	if free, _, _, _ := r.slotFreeLocked(lim, w.provider); free && !r.olderWaiterLocked(w, w.provider) {
		w.setState(func(w *Worker) { w.waitingSlot, w.waitingSlotSince = false, time.Time{} })
		return true
	}
	return false
}

// slotProgress tells the worker's card that it waits ("waiting") or that
// the wait ended ("") - the GUI shows "waiting for a free slot".
func slotProgress(emit func(WorkerProgressEvent), w *Worker, running, limit int, waiting bool) {
	if emit == nil {
		return
	}
	status, out := "", ""
	if waiting {
		status = "waiting"
		out = strconv.Itoa(running) + "/" + strconv.Itoa(limit)
	}
	emit(WorkerProgressEvent{TaskID: w.ID, Agent: w.Agent, Kind: "waiting_slot", Status: status, Output: out})
}

// emitNotice shows a notice line in the conversation (nil-safe).
func (l *Loop) emitNotice(text string) {
	if l != nil {
		l.Emit(NoticeEvent{Text: text})
	}
}
