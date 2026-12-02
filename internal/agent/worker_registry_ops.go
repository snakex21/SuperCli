package agent

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"supercli/internal/system/config"
)

func NewWorkerRegistry() *WorkerRegistry {
	return &WorkerRegistry{
		workers:   make(map[string]*Worker),
		evicted:   make(map[string]EvictedWorker),
		retention: envPositiveInt("SUPERCLI_WORKER_RETENTION", DefaultFinishedWorkerRetention),
		maxActive: envPositiveInt("SUPERCLI_MAX_ACTIVE_WORKERS", DefaultMaxActiveWorkers),
	}
}

// envPositiveInt reads a positive-integer env override, falling back
// to def when unset, unparsable, or non-positive.
func envPositiveInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func (r *WorkerRegistry) Add(agentName, description string, loop *Loop) *Worker {
	if r == nil {
		return nil
	}
	w, _ := r.add(agentName, description, loop, false)
	return w
}

// TryAdd is Add with the active-worker cap enforced: when maxActive
// workers are already active (created/running) it returns a clear
// error instead of registering a new one. The task tool uses this so
// an over-eager coordinator cannot fan out unbounded concurrent
// workers; Add (no cap) stays for callers/tests that manage their own
// concurrency.
func (r *WorkerRegistry) TryAdd(agentName, description string, loop *Loop) (*Worker, error) {
	return r.TryAddFor("", agentName, description, loop)
}

// TryAddFor is TryAdd for a worker whose model calls go to provider (the
// per-provider cap of max_parallel_agents_per_provider applies to it).
func (r *WorkerRegistry) TryAddFor(provider, agentName, description string, loop *Loop) (*Worker, error) {
	if r == nil {
		return nil, fmt.Errorf("worker registry is nil")
	}
	return r.add(agentName, description, loop, true, provider)
}

// SetConcurrencyLimits applies the settings: max nil = built-in default
// (env SUPERCLI_MAX_ACTIVE_WORKERS or DefaultMaxActiveWorkers), 0 = no
// limit; perProvider caps running workers per provider name (0 = none).
// Running workers are never stopped by a lower limit; it applies to the
// next start.
func (r *WorkerRegistry) SetConcurrencyLimits(max *int, perProvider map[string]int) {
	if r == nil {
		return
	}
	limit := envPositiveInt("SUPERCLI_MAX_ACTIVE_WORKERS", DefaultMaxActiveWorkers)
	// Unset = auto (from the machine and recent 429s), unless the env
	// override pins a number.
	auto := strings.TrimSpace(os.Getenv("SUPERCLI_MAX_ACTIVE_WORKERS")) == ""
	if max != nil && *max >= 0 {
		limit, auto = *max, false
	}
	var per map[string]int
	for name, n := range perProvider {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" && n > 0 {
			if per == nil {
				per = map[string]int{}
			}
			per[name] = n
		}
	}
	r.mu.Lock()
	r.maxActive = limit
	r.autoMax = auto
	r.providerLimits = per
	r.mu.Unlock()
}

// ConcurrencyLimits reports the caps in force (0 = unlimited); an auto cap
// is reported at its current value.
func (r *WorkerRegistry) ConcurrencyLimits() (max int, perProvider map[string]int) {
	if r == nil {
		return 0, nil
	}
	max = r.effectiveMaxActive()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]int, len(r.providerLimits))
	for k, v := range r.providerLimits {
		out[k] = v
	}
	return max, out
}

// autoMaxActive is the auto worker limit (a seam for tests).
var autoMaxActive = config.AutoParallelAgents

// effectiveMaxActive is the global cap now (0 = unlimited). It reads the
// machine load without holding the registry lock.
func (r *WorkerRegistry) effectiveMaxActive() int {
	r.mu.RLock()
	max, auto := r.maxActive, r.autoMax
	r.mu.RUnlock()
	if auto {
		return autoMaxActive()
	}
	return max
}

// slotFreeLocked reports whether a worker of provider may run now under the
// global cap max, with the counts for the facts. Caller holds mu.
func (r *WorkerRegistry) slotFreeLocked(max int, provider string) (free bool, active, limit int, setting string) {
	active = r.activeCountLocked()
	if max > 0 && active >= max {
		return false, active, max, "max_parallel_agents"
	}
	name := strings.ToLower(strings.TrimSpace(provider))
	if plimit := r.providerLimits[name]; name != "" && plimit > 0 {
		n := 0
		for _, w := range r.workers {
			if strings.EqualFold(w.provider, name) && w.countsActive() {
				n++
			}
		}
		if n >= plimit {
			return false, n, plimit, "max_parallel_agents_per_provider (" + name + ")"
		}
	}
	return true, active, max, ""
}

// startContinuation reserves a slot under the same lock as TryAdd. Checking
// without changing status here lets concurrent follow-ups all see a free slot.
// Caller holds w.runMu; lock order is registry mu -> worker stateMu.
func (r *WorkerRegistry) startContinuation(w *Worker) error {
	max := r.effectiveMaxActive()
	r.mu.Lock()
	defer r.mu.Unlock()
	if registered, ok := r.workers[w.ID]; !ok || registered != w {
		if evicted, ok := r.evicted[w.ID]; ok {
			return fmt.Errorf("worker %s was evicted; start a new task instead. Summary: %s", w.ID, evicted.Line())
		}
		return fmt.Errorf("unknown worker %q", w.ID)
	}
	switch w.status() {
	case "created", "running":
		return fmt.Errorf("worker %s is already running; its current task must finish before a follow-up", w.ID)
	}
	if free, _, _, _ := r.slotFreeLocked(max, w.provider); !free || r.olderWaiterLocked(w, w.provider) {
		// Over the limit: the follow-up waits for a free slot instead of
		// being refused (worker_queue.go).
		w.setState(func(w *Worker) { w.Status, w.waitingSlot, w.waitingSlotSince = "created", true, time.Now() })
		return nil
	}
	w.setState(func(w *Worker) { w.Status = "running" })
	return nil
}

func (r *WorkerRegistry) add(agentName, description string, loop *Loop, enforceLimit bool, provider ...string) (*Worker, error) {
	providerName := ""
	if len(provider) > 0 {
		providerName = strings.ToLower(strings.TrimSpace(provider[0]))
	}
	max := 0
	if enforceLimit {
		max = r.effectiveMaxActive()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Over the limit, the worker is registered waiting for a free slot: the
	// task is queued, never refused (worker_queue.go).
	waiting := false
	if enforceLimit {
		free, _, _, _ := r.slotFreeLocked(max, providerName)
		waiting = !free || r.olderWaiterLocked(nil, providerName)
	}
	id := fmt.Sprintf("worker-%d", r.seq.Add(1))
	now := time.Now()
	w := &Worker{
		ID:          id,
		Agent:       agentName,
		Description: description,
		Loop:        loop,
		CreatedAt:   now,
		UpdatedAt:   now,
		Status:      "created",
		registry:    r,
		provider:    providerName,
	}
	if waiting {
		w.waitingSlot, w.waitingSlotSince = true, now
	}
	r.workers[id] = w
	r.evictLocked()
	return w, nil
}

// activeCountLocked counts created/running workers (not those waiting for
// a slot). Caller holds mu.
func (r *WorkerRegistry) activeCountLocked() int {
	n := 0
	for _, w := range r.workers {
		if w.countsActive() {
			n++
		}
	}
	return n
}

// countsActive: created or running, and not waiting for a slot.
func (w *Worker) countsActive() bool {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return (w.Status == "created" || w.Status == "running") && !w.waitingSlot
}

// evictLocked applies the retention policy: when more than retention
// FINISHED workers (done/failed/stopped) are held, the oldest by
// UpdatedAt are dropped from the registry and replaced by compact
// EvictedWorker summaries. Active workers are never touched. Caller
// holds mu (write). Lock order is registry mu → worker stateMu, the
// same as every other registry read path (Counts, List+Snapshot).
func (r *WorkerRegistry) evictLocked() {
	if r.retention <= 0 || r.evicted == nil {
		return
	}
	var finished []*Worker
	for _, w := range r.workers {
		switch w.status() {
		case "done", "failed", "stopped":
			finished = append(finished, w)
		}
	}
	if len(finished) <= r.retention {
		return
	}
	sort.Slice(finished, func(i, j int) bool {
		si, sj := finished[i].Snapshot(), finished[j].Snapshot()
		if si.UpdatedAt.Equal(sj.UpdatedAt) {
			return workerSeq(si.ID) < workerSeq(sj.ID)
		}
		return si.UpdatedAt.Before(sj.UpdatedAt)
	})
	for _, w := range finished[:len(finished)-r.retention] {
		r.evicted[w.ID] = w.evictionSnapshot()
		delete(r.workers, w.ID)
	}
}

// Evicted returns the kept summary of a worker pruned by the
// retention policy, if any.
func (r *WorkerRegistry) Evicted(id string) (EvictedWorker, bool) {
	if r == nil {
		return EvictedWorker{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.evicted[id]
	return e, ok
}

// EvictedList returns all kept eviction summaries ordered by numeric
// worker id, for the /workers panel.
func (r *WorkerRegistry) EvictedList() []EvictedWorker {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]EvictedWorker, 0, len(r.evicted))
	for _, e := range r.evicted {
		out = append(out, e)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return workerSeq(out[i].ID) < workerSeq(out[j].ID)
	})
	return out
}

func (r *WorkerRegistry) Get(id string) (*Worker, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	w, ok := r.workers[id]
	return w, ok
}

// List returns all workers ordered by their numeric id (worker-1,
// worker-2, ...).
func (r *WorkerRegistry) List() []*Worker {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]*Worker, 0, len(r.workers))
	for _, w := range r.workers {
		out = append(out, w)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return workerSeq(out[i].ID) < workerSeq(out[j].ID)
	})
	return out
}

// Stop cancels the worker with the given id. The error explains why a
// stop did not happen (unknown id, not running).
func (r *WorkerRegistry) Stop(id string) error {
	w, ok := r.Get(id)
	if !ok {
		if e, evicted := r.Evicted(id); evicted {
			return fmt.Errorf("worker %s was evicted (finished workers beyond retention are pruned); it is not running. Summary: %s", id, e.Line())
		}
		return fmt.Errorf("unknown worker %q", id)
	}
	if !w.Stop() {
		if w.waitingForSlot() {
			// Waiting for a slot without a waiter yet: it never runs.
			w.setState(func(w *Worker) {
				w.waitingSlot = false
				w.Status, w.UpdatedAt = "stopped", time.Now()
				w.LastError = fmt.Sprintf("worker %s %v", w.ID, errStoppedWaiting)
			})
			r.persist(w)
			return nil
		}
		if workerPaused(w.status()) && w.runMu.TryLock() {
			// A paused worker has no run to cancel: the decision to stop it
			// is saved as its final state (loop_escalation.go).
			w.setState(func(w *Worker) {
				w.Status, w.UpdatedAt = "stopped", time.Now()
				w.LastError = "stopped by the coordinator while paused: " + w.LastError
			})
			r.persist(w)
			w.runMu.Unlock()
			return nil
		}
		return fmt.Errorf("worker %s is not running (status: %s)", id, w.status())
	}
	return nil
}

func workerSeq(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "worker-"))
	return n
}

// WorkerCounts summarizes the registry by status for the status bar.
// Running counts workers currently executing; Done/Failed/Stopped are
// terminal; Total is everything ever spawned this process.
type WorkerCounts struct {
	Running int
	Waiting int // waiting for a free slot (worker_queue.go)
	Done    int
	Failed  int
	Stopped int
	Total   int
}

// Counts tallies workers by status. Safe to call from the TUI render
// path; it takes the registry read lock and each worker's state read
// lock (same contract as Snapshot).
func (r *WorkerRegistry) Counts() WorkerCounts {
	var c WorkerCounts
	if r == nil {
		return c
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, w := range r.workers {
		c.Total++
		switch w.status() {
		case "running", "created":
			if w.waitingForSlot() {
				c.Waiting++
				continue
			}
			c.Running++
		case "done":
			c.Done++
		case "failed":
			c.Failed++
		case "stopped":
			c.Stopped++
		}
	}
	// Evicted workers were spawned this process too: keep Total (and the
	// terminal buckets) meaning "everything ever spawned", not "still held".
	for _, e := range r.evicted {
		c.Total++
		switch e.Status {
		case "done":
			c.Done++
		case "failed":
			c.Failed++
		case "stopped":
			c.Stopped++
		}
	}
	return c
}

// StatusTile renders a one-line worker summary for the status bar, or
// "" when nothing has been spawned yet. Example: "2 running · 1 done".
func (c WorkerCounts) StatusTile() string {
	if c.Total == 0 {
		return ""
	}
	var seg []string
	if c.Running > 0 {
		seg = append(seg, fmt.Sprintf("%d running", c.Running))
	}
	if c.Done > 0 {
		seg = append(seg, fmt.Sprintf("%d done", c.Done))
	}
	if c.Failed > 0 {
		seg = append(seg, fmt.Sprintf("%d failed", c.Failed))
	}
	if c.Stopped > 0 {
		seg = append(seg, fmt.Sprintf("%d stopped", c.Stopped))
	}
	if len(seg) == 0 {
		return ""
	}
	return strings.Join(seg, " · ")
}
