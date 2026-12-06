package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"supercli/internal/tools/core"
)

// WorkerActivity is the last observed tool activity, not an exclusive current tool.
// It deliberately contains no tool output, error body, or model reasoning.
type WorkerActivity struct {
	Kind   string `json:"kind"`
	Tool   string `json:"tool"`
	Args   string `json:"args"`
	CallID string `json:"call_id"`
	At     int64  `json:"at"`
}

// Worker is a persistent child loop created by the task tool. It keeps its
// own message history so the coordinator can continue it with send_message
// instead of dragging that context into the main chat.
type Worker struct {
	ID          string
	Agent       string
	Description string
	// Model is the worker's backend model when it differs from the
	// coordinator's (config `task_model`). "" = same backend; the
	// summary line then stays in its historical single-model format.
	Model     string
	Loop      *Loop
	CreatedAt time.Time

	// Mutable run state, guarded by stateMu. The run goroutine updates
	// these mid-run while the TUI status bar and "/workers" read them via
	// Snapshot/Counts, so every access outside single-threaded setup code
	// must hold stateMu.
	UpdatedAt  time.Time
	Status     string
	LastResult string
	LastError  string
	// endCause: why the last run ended, classified from its typed error
	// (worker_end_cause.go); "" while running or after success.
	endCause  string
	TokensIn  int
	TokensOut int
	Steps     int // model turns consumed across all runs
	// run* count the run in progress (added to the totals above when it
	// ends); Snapshot reports totals plus these, so a running worker's
	// steps and tokens grow live instead of reading 0 until it finishes.
	runTokensIn, runTokensOut, runSteps int
	ToolNames                           []string
	Runs                                int
	// CommandsRun / ChecksRun count the commands (and recognisable checks:
	// tests, builds, linters) the worker ran over its whole life. Saved with
	// the worker and never cleared by a resume, unlike ToolNames.
	CommandsRun  int
	ChecksRun    int
	activity     WorkerActivity // last observed tool event; guarded by stateMu
	lastEvidence string         // bounded latest-run observations; guarded by stateMu
	// review is set when a run ended "done" but its result needs a human
	// look (no file changes, or the project's verify command failed).
	// Guarded by stateMu; cleared when a run starts.
	review string
	// reviewHook computes review after a successful run from the workspace
	// fingerprint reviewSnapshot took when it started (set by AgentTool).
	reviewHook     func(context.Context, *Worker, string) string
	reviewSnapshot func(context.Context, *Worker) string
	uiActivity     json.RawMessage // immutable latest-run UI trail; guarded by stateMu
	live           WorkerLiveness  // current run's liveness; guarded by stateMu
	// runStartedAt/runEndedAt bound the current (or last) run; guarded by
	// stateMu. Zero end while the run is in progress.
	runStartedAt, runEndedAt time.Time
	liveUI                   *workerUIActivity // current run's UI journal; guarded by stateMu
	// diskFreeStart/diskFreeEnd: free bytes on the workspace drive when the
	// last run started and ended (0 = unknown); guarded by stateMu.
	diskFreeStart, diskFreeEnd int64
	// reasoningEffort follows this worker across background runs and continuations.
	// It is applied only inside the worker loop, never to coordinator verdicts.
	reasoningEffort   string
	uiModel           string
	uiReasoningEffort string
	uiFast            bool // Codex fast mode on for uiModel
	// waitingSlot: the worker's run waits for a free slot (worker limit
	// reached); it is not counted as active (worker_queue.go).
	waitingSlot      bool
	waitingSlotSince time.Time
	// waitingSlotSeq orders waiters that queued within one clock tick
	// (Windows' monotonic clock is coarse): first come, first served.
	waitingSlotSeq uint64
	// overLimit says why the worker started over the limit (a task waits
	// for it, worker_autolimit.go); the coordinator hears it once.
	overLimit string
	// loopMark is the worker's progress (file changes / distinct results)
	// at its last loop pause; resumes after loop pauses with the same mark
	// share one cap (loop_escalation.go).
	loopMark string

	// progress is installed by AgentTool before the first run. It is immutable
	// afterwards and emits best-effort UI events through the parent loop.
	progress func(WorkerProgressEvent)

	// runMu serializes runs: runWorkerLoop holds it for the whole run so
	// a worker executes at most one prompt at a time.
	runMu sync.Mutex
	// stateMu guards the mutable state fields above. It is only ever held
	// briefly (copying fields), never across Loop/provider calls, and is
	// always acquired after runMu when both are needed.
	stateMu sync.RWMutex

	// cancelMu guards cancel separately from runMu: runWorkerLoop holds
	// runMu for the whole run, and Stop must be callable mid-run.
	cancelMu sync.Mutex
	cancel   context.CancelFunc
	stopped  bool

	// provider names the backend the worker's model calls go to (for the
	// per-provider concurrency cap); immutable after setup.
	provider string

	// Persistence identity (worker_persist.go), immutable after setup.
	sessionID string
	baseDir   string
	registry  *WorkerRegistry
}

// setCancel installs the cancel function for the current run.
func (w *Worker) setCancel(c context.CancelFunc) {
	w.cancelMu.Lock()
	w.cancel = c
	w.stopped = false
	w.cancelMu.Unlock()
}

// clearCancel removes the cancel function after a run ends and reports
// whether the run was stopped via Stop.
func (w *Worker) clearCancel() bool {
	w.cancelMu.Lock()
	defer w.cancelMu.Unlock()
	w.cancel = nil
	return w.stopped
}

// Stop cancels the worker's current run (if any). Returns true when a
// running worker was signalled.
func (w *Worker) Stop() bool {
	w.cancelMu.Lock()
	defer w.cancelMu.Unlock()
	if w.cancel == nil {
		return false
	}
	w.stopped = true
	w.cancel()
	w.cancel = nil
	return true
}

// Snapshot is a copy of the worker's reportable state, safe to render
// without holding locks.
type Snapshot struct {
	WorkerModel     string
	ReasoningEffort string
	Fast            bool // the worker's model runs with Codex fast mode
	ID              string
	Agent           string
	Description     string
	Model           string
	Status          string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LastError       string
	TokensIn        int
	TokensOut       int
	Steps           int
	ToolNames       []string
	Runs            int
	CommandsRun     int
	ChecksRun       int
	Activity        WorkerActivity
	// Live is the running worker's current phase and last progress time.
	Live WorkerLiveness
	// RunStartedAt/RunEndedAt bound the current or last run (zero when not
	// known; zero end while it runs).
	RunStartedAt, RunEndedAt time.Time
	// SessionID names the conversation the worker belongs to ("" when not
	// persisted). The registry is process-wide, so ids alone do not identify
	// a conversation's worker.
	SessionID string
	// Review: the run ended "done" but needs checking (why, in English;
	// "review: ..." lines). Empty when the result needs no extra look.
	Review string
	// DiskFree is the free space on the workspace drive when the last run
	// ended and DiskUsed what the run took of it (negative: freed); both 0
	// when unknown.
	DiskFree, DiskUsed int64
	// LoopMark: progress at the last loop pause ("" = none recorded).
	LoopMark string
	// WaitingSlot: queued until a worker slot frees (worker_queue.go).
	WaitingSlot bool
	// Alert: the last watchdog or loop alert of its run and when
	// (auto_stop.go); "" when none.
	Alert   string
	AlertAt time.Time
	// EndCause: why the last run ended (worker_end_cause.go); "" while it
	// runs, after success and for a worker loaded from storage.
	EndCause string
}

// Snapshot returns the current reportable state. It takes stateMu (not
// runMu, which is held for the whole run) so it can be called safely from
// the TUI/"/workers" while the run goroutine updates the worker.
func (w *Worker) Snapshot() Snapshot {
	var alert string
	var alertAt time.Time
	if loop := w.loopForAlert(); loop != nil {
		alert, alertAt = loop.alert.get()
	}
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return Snapshot{
		Alert:           alert,
		AlertAt:         alertAt,
		ID:              w.ID,
		Agent:           w.Agent,
		Description:     w.Description,
		Model:           w.Model,
		WorkerModel:     w.uiModel,
		ReasoningEffort: w.uiReasoningEffort,
		Fast:            w.uiFast,
		LoopMark:        w.loopMark,
		WaitingSlot:     w.waitingSlot,
		Status:          w.Status,
		CreatedAt:       w.CreatedAt,
		UpdatedAt:       w.UpdatedAt,
		LastError:       w.LastError,
		EndCause:        w.endCause,
		TokensIn:        w.TokensIn + w.runTokensIn,
		TokensOut:       w.TokensOut + w.runTokensOut,
		Steps:           w.Steps + w.runSteps,
		ToolNames:       append([]string(nil), w.ToolNames...),
		Runs:            w.Runs,
		CommandsRun:     w.CommandsRun,
		ChecksRun:       w.ChecksRun,
		Activity:        w.activity,
		Live:            w.live,
		RunStartedAt:    w.runStartedAt,
		RunEndedAt:      w.runEndedAt,
		SessionID:       w.sessionID,
		Review:          w.review,
		DiskFree:        w.diskFreeEnd,
		DiskUsed:        diskUsed(w.diskFreeStart, w.diskFreeEnd),
	}
}

func diskUsed(start, end int64) int64 {
	if start <= 0 || end <= 0 {
		return 0
	}
	return start - end
}

func (w *Worker) emitProgress(ev WorkerProgressEvent) {
	if w == nil || w.progress == nil {
		return
	}
	ev.TaskID = w.ID
	ev.Agent = w.Agent
	w.progress(ev)
}

// setState applies a state mutation under stateMu. The callback must only
// touch the state fields — never call back into the loop/provider while
// stateMu is held.
func (w *Worker) setState(fn func(w *Worker)) {
	w.stateMu.Lock()
	before := w.Status
	fn(w)
	// The current run's working time for the GUI: it starts when the worker
	// begins running and ends when it leaves "running".
	if w.Status == "running" && before != "running" {
		w.runStartedAt, w.runEndedAt = time.Now(), time.Time{}
	} else if before == "running" && w.Status != "running" && !w.runStartedAt.IsZero() {
		w.runEndedAt = time.Now()
	}
	w.stateMu.Unlock()
}

// status returns the current status under the state lock.
func (w *Worker) status() string {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return w.Status
}

// Worker retention and concurrency defaults ("just works": empty
// config = the best version, no new toml knobs). Both are process-wide
// constants with an env escape hatch for unusual setups:
//
//   - DefaultFinishedWorkerRetention caps how many FINISHED workers
//     (done/failed/stopped) the registry keeps alive. Every worker
//     holds its whole Loop — the full conversation history — so an
//     unbounded registry is a slow memory leak in long sessions. The
//     oldest finished workers (LRU by UpdatedAt) are evicted; a compact
//     result summary is kept so /workers, send_message and task_stop
//     can say "evicted, here is what it did" instead of "unknown".
//     Override: SUPERCLI_WORKER_RETENTION.
//   - DefaultMaxActiveWorkers caps CONCURRENT active (created/running)
//     workers of a registry without settings. With settings the cap is
//     max_parallel_agents, "auto" by default (CPU cores, RAM, recent
//     429s). A new task or follow-up over the limit is queued, never
//     refused: it waits for a free slot in the background
//     (worker_queue.go). Active workers are NEVER evicted. Override:
//     SUPERCLI_MAX_ACTIVE_WORKERS.
const (
	DefaultFinishedWorkerRetention = 20
	DefaultMaxActiveWorkers        = 6
)

// evictedResultHead/Tail cap the kept LastResult of an evicted worker
// (core.HeadTail convention: head + omission marker + tail).
const (
	evictedResultHead = 300
	evictedResultTail = 100
)

// EvictedWorker is the compact snapshot kept after a finished worker
// is evicted from the registry: enough to answer "what did it do"
// without holding the Loop (and thus the whole conversation) alive.
type EvictedWorker struct {
	ID         string
	Agent      string
	Model      string
	Status     string
	LastError  string
	LastResult string // capped via core.HeadTail
	TokensIn   int
	TokensOut  int
	Steps      int
	UpdatedAt  time.Time
}

// Line renders the one-line summary used in errors and /workers.
func (e EvictedWorker) Line() string {
	s := fmt.Sprintf("%s (%s, %s) · %d steps · %d in/%d out tok",
		e.ID, e.Agent, e.Status, e.Steps, e.TokensIn, e.TokensOut)
	if e.Model != "" {
		s += " · model=" + e.Model
	}
	if e.LastError != "" {
		s += " · error: " + e.LastError
	}
	if strings.TrimSpace(e.LastResult) != "" {
		s += " · result: " + strings.TrimSpace(e.LastResult)
	}
	return s
}

// evictionSnapshot copies the fields kept after eviction, under the
// worker's state lock (same contract as Snapshot).
func (w *Worker) evictionSnapshot() EvictedWorker {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return EvictedWorker{
		ID:         w.ID,
		Agent:      w.Agent,
		Model:      w.Model,
		Status:     w.Status,
		LastError:  w.LastError,
		LastResult: core.HeadTail(w.LastResult, evictedResultHead, evictedResultTail),
		TokensIn:   w.TokensIn,
		TokensOut:  w.TokensOut,
		Steps:      w.Steps,
		UpdatedAt:  w.UpdatedAt,
	}
}

// WorkerRegistry stores live/completed workers for the current process.
type WorkerRegistry struct {
	mu      sync.RWMutex
	seq     atomic.Uint64
	waitSeq atomic.Uint64 // order of workers entering the queue
	workers map[string]*Worker
	// evicted keeps compact summaries of finished workers pruned by the
	// retention policy, so references by id stay answerable. Guarded by mu.
	evicted map[string]EvictedWorker
	// retention is set once at construction (env-overridable constant).
	// maxActive (0 = unlimited) and providerLimits come from settings
	// (max_parallel_agents[_per_provider]) via SetConcurrencyLimits and
	// are guarded by mu.
	retention      int
	maxActive      int
	autoMax        bool // max_parallel_agents unset: derived from facts (worker_autolimit.go)
	providerLimits map[string]int
	// rateHolds hold a provider's workers after its HTTP 429s (auto only);
	// waits are who waits on whom (deadlock yield). Guarded by mu.
	rateHolds map[string]*rateHold
	waits     map[string]map[string]int
	// store persists resumable workers (worker_persist.go). Guarded by mu.
	store WorkerStore
}
