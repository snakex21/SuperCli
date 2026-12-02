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
// by itself when a slot frees, oldest waiter first. Stopping it while it
// waits ends it as stopped. The limit itself is "auto" by default: derived
// from the CPU cores and RAM and lowered after recent HTTP 429s
// (config.AutoParallelAgents).

// workerSlotPoll is how often a waiting worker checks for a free slot.
var workerSlotPoll = 500 * time.Millisecond

// errStoppedWaiting ends a worker stopped while it waited for a slot.
var errStoppedWaiting = errors.New("stopped while waiting for a free worker slot")

// olderWaiterLocked reports another worker of the same provider that has
// been waiting longer (first come, first served within a provider; waiters
// of other providers never hold this one back). Caller holds mu.
func (r *WorkerRegistry) olderWaiterLocked(self *Worker, provider string) bool {
	var since time.Time
	if self != nil {
		self.stateMu.RLock()
		since = self.waitingSlotSince
		self.stateMu.RUnlock()
	}
	for _, w := range r.workers {
		if w == self || !strings.EqualFold(w.provider, provider) {
			continue
		}
		w.stateMu.RLock()
		waiting, at, status := w.waitingSlot, w.waitingSlotSince, w.Status
		w.stateMu.RUnlock()
		if !waiting || status != "created" {
			continue
		}
		if self == nil || since.IsZero() || at.Before(since) {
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
	max := r.effectiveMaxActive()
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, running, limit, setting = r.slotFreeLocked(max, w.provider)
	if setting == "" {
		setting = "max_parallel_agents"
	}
	return running, limit, setting
}

// WorkerQueuedNotice is the UI line of a worker that waits for a slot (the
// GUI and TUI translate it by pattern).
func WorkerQueuedNotice(id string, running, limit int) string {
	return fmt.Sprintf("%s is waiting for a free slot (%d running, limit %d)", id, running, limit)
}

// queuedFacts is the coordinator's fact line about a waiting worker.
func (r *WorkerRegistry) queuedFacts(w *Worker) string {
	running, limit, setting := r.queueFacts(w)
	auto := ""
	if setting == "max_parallel_agents" && r.autoLimit() {
		auto = " auto: from CPU cores, RAM and recent HTTP 429s"
	}
	return fmt.Sprintf("%s is waiting for a free slot: %d workers running, limit %d (setting %s%s). It starts by itself when a worker finishes; nothing was refused. "+
		"Stop a worker you no longer need with task_stop to start it sooner, or stop this one.", w.ID, running, limit, setting, auto)
}

func (r *WorkerRegistry) autoLimit() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.autoMax
}

// waitForSlot blocks until w may run (then it is no longer waiting), ctx
// ends, or w is stopped. onWait hears the facts once.
func (r *WorkerRegistry) waitForSlot(ctx context.Context, w *Worker, onWait func(running, limit int)) error {
	if r == nil || !w.waitingForSlot() {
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
		max := r.effectiveMaxActive()
		r.mu.Lock()
		if free, _, _, _ := r.slotFreeLocked(max, w.provider); free && !r.olderWaiterLocked(w, w.provider) {
			w.setState(func(w *Worker) { w.waitingSlot, w.waitingSlotSince = false, time.Time{} })
			r.mu.Unlock()
			return nil
		}
		r.mu.Unlock()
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
