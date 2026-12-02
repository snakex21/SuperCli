package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"supercli/internal/checkpoint"
	"supercli/internal/llm"
	"supercli/internal/tools"
	"supercli/internal/tools/core"
)

func reviseInstruction(instruction string, sieve sieveResult) string {
	var b strings.Builder
	b.WriteString("Your previous attempt was reviewed and needs revision.\n\n")
	if strings.TrimSpace(instruction) != "" {
		b.WriteString("Reviewer instruction: " + strings.TrimSpace(instruction) + "\n\n")
	}
	if !sieve.Green && !sieve.Skipped {
		fmt.Fprintf(&b, "The verify command `%s` is still failing (exit %d):\n%s\n\n",
			sieve.Command, sieve.Exit, sieve.Output)
	}
	b.WriteString("Fix the change and confirm the verify commands pass. Report only what you changed.")
	return b.String()
}

// draftVerifyHandback renders the coordinator-facing text when the ladder ends
// without a clean ACCEPT: the best draft plus the diff and sieve evidence, so
// the coordinator's big model can take over from an informed position.
func draftVerifyHandback(best, diff string, sieve sieveResult, outcome string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[draft-verify: %s — the worker draft was NOT auto-accepted]\n\n", outcome)
	b.WriteString("Worker's last report:\n" + strings.TrimSpace(best) + "\n\n")
	if !sieve.Green && !sieve.Skipped {
		fmt.Fprintf(&b, "Objective sieve RED — `%s` exited %d:\n%s\n\n", sieve.Command, sieve.Exit, sieve.Output)
	}
	if strings.TrimSpace(diff) != "" {
		b.WriteString("Diff so far:\n" + diff + "\n\n")
	}
	b.WriteString("Verify and finish this yourself using the evidence above.")
	return b.String()
}

// sandboxRoot is the directory the sieve and diff run in: the worker's inherited
// sandbox root, falling back to the process CWD when there is no parent loop.
func (a *AgentTool) sandboxRoot() string {
	if a.ParentLoop != nil && a.ParentLoop.baseDir != "" {
		return a.ParentLoop.baseDir
	}
	wd, _ := os.Getwd()
	return wd
}

// emitDraftVerify logs the economics line to the parent loop (if any) so the
// user can measure whether the ladder pays off.
func (a *AgentTool) emitDraftVerify(tel draftVerifyTelemetry) {
	if a.ParentLoop != nil {
		a.ParentLoop.Emit(NoticeEvent{Text: tel.Line()})
	}
}

// childLoopSettings freezes tool/cache settings for the backend actually selected.
// A failed worker probe must fall back to the parent's settings and workspace.
func (a *AgentTool) childLoopSettings(prov llm.Provider) (thin, stable, hoist bool, baseDir string) {
	if a.ParentLoop != nil {
		thin, stable, hoist, baseDir = a.ParentLoop.thinTools, a.ParentLoop.stableToolset, a.ParentLoop.catalogHoist, a.ParentLoop.baseDir
	}
	if a.WorkerProfile != nil && a.WorkerProvider != nil && prov == a.WorkerProvider {
		thin, stable, hoist = a.WorkerProfile.ThinTools, a.WorkerProfile.StableToolset, a.WorkerProfile.CatalogHoist
	}
	return
}

// ensureWorkerDiscovery exposes only the already-restricted registry. Thin
// workers need both schema discovery and dispatch even when their functional
// allowlist omits these plumbing tools (e.g. the built-in code worker).
func ensureWorkerDiscovery(reg *tools.Registry) {
	if _, ok := reg.Get("tool_search"); !ok {
		reg.MustRegister(tools.NewToolSearcher(reg, nil).Spec())
	}
	reg.MarkAlwaysOn("tool_search")
	if _, ok := reg.Get(invokeToolName); !ok {
		reg.MustRegister(NewInvokeTool(reg).Spec())
	}
	reg.MarkAlwaysOn(invokeToolName)
}

// workerProvider picks the LLM backend for a new worker: the
// configured WorkerProvider when it is set and (checked once, on the
// first delegation) passes WorkerPing, else the explicit Provider or, for
// same-parent construction, the coordinator's current provider.
// An unreachable worker backend downgrades every delegation
// for the rest of the process with a single warning line — never a
// hard error, so a dead second host cannot break delegation itself.
func (a *AgentTool) workerProvider(ctx context.Context) llm.Provider {
	if a.WorkerProvider == nil {
		return a.coordinatorProvider()
	}
	if a.WorkerPing == nil {
		return a.WorkerProvider
	}
	for {
		if ctx.Err() != nil {
			return a.WorkerProvider
		}
		a.workerProbeMu.Lock()
		if a.workerProbed {
			down := a.workerDown
			a.workerProbeMu.Unlock()
			if down {
				return a.coordinatorProvider()
			}
			return a.WorkerProvider
		}
		if done := a.workerProbeDone; done != nil {
			a.workerProbeMu.Unlock()
			select {
			case <-ctx.Done():
				return a.WorkerProvider
			case <-done:
				continue
			}
		}
		done := make(chan struct{})
		a.workerProbeDone = done
		a.workerProbeMu.Unlock()

		err, canceled := a.probeWorkerBackend(ctx, done)
		if !canceled && err != nil {
			fallback := a.coordinatorProvider()
			if a.ParentLoop != nil {
				a.ParentLoop.Emit(NoticeEvent{Text: fmt.Sprintf(
					"task: worker model %q unreachable (%v) — falling back to %q",
					a.WorkerProvider.Name(), err, fallback.Name())})
			}
			return fallback
		}
		return a.WorkerProvider
	}
}

// A TUI model/account switch replaces the parent's live provider while the
// AgentTool may still hold its startup provider. Constructor-created defaults
// inherit this current backend; explicit injections and legacy literals do not.
// Configured workers and existing continuations keep their selected backend.
func (a *AgentTool) coordinatorProvider() llm.Provider {
	if a.inheritParentProvider && a.ParentLoop != nil && a.ParentLoop.provider != nil {
		return a.ParentLoop.provider
	}
	return a.Provider
}

// Provider identity must not be inferred from a model/transport name: two
// separate hosts can advertise the same name. Custom value providers may be
// incomparable, so preserve their explicit backend rather than panic or guess.
func sameProviderInstance(a, b llm.Provider) bool {
	return a != nil && b != nil && reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

// probeWorkerBackend publishes a result only after a completed, uncanceled
// check. Always release waiters, including if a custom probe panics and its
// caller recovers it; otherwise the next delegation could wait forever.
func (a *AgentTool) probeWorkerBackend(ctx context.Context, done chan struct{}) (err error, canceled bool) {
	completed := false
	defer func() {
		canceled = !completed || ctx.Err() != nil
		a.workerProbeMu.Lock()
		if !canceled {
			a.workerProbed = true
			a.workerDown = err != nil
		}
		a.workerProbeDone = nil
		close(done)
		a.workerProbeMu.Unlock()
	}()
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = a.WorkerPing(pctx)
	completed = true
	return
}

// defaultAgentKind is the worker used when task is called without an
// explicit agent. It must be registered (BuiltinSubAgents provides it).
const defaultAgentKind = "general"

// advisorAgentKind is the read-only "second opinion" worker selected by
// task's advise:true flag (Task B). Registered by BuiltinSubAgents.
const advisorAgentKind = "advisor"

// Shared context for an advisor is a recent tail with clipped tool results:
// a (possibly paid) second opinion should not re-read the whole session.
const (
	advisorSeedMessages  = 12
	advisorSeedToolBytes = 1500
)

// advisorSeed keeps the last user request plus the recent tail, never
// starting on an orphaned tool result, and clips long tool outputs.
func advisorSeed(msgs []llm.Message) []llm.Message {
	start := len(msgs) - advisorSeedMessages
	if start < 0 {
		start = 0
	}
	for start < len(msgs) && msgs[start].Role == llm.RoleTool {
		start++
	}
	out := make([]llm.Message, 0, advisorSeedMessages+1)
	for i := len(msgs) - 1; i >= 0; i-- {
		if isConversationUserTurn(msgs[i]) {
			if i < start {
				out = append(out, msgs[i])
			}
			break
		}
	}
	for _, m := range msgs[start:] {
		if m.Role == llm.RoleTool && len(m.Parts) == 0 && len(m.Content) > advisorSeedToolBytes {
			cut := advisorSeedToolBytes
			for cut > 0 && !utf8.RuneStart(m.Content[cut]) {
				cut--
			}
			m.Content = m.Content[:cut] + "\n[… clipped for advisor]"
		}
		out = append(out, m)
	}
	return out
}

func (a *AgentTool) startBackgroundWorker(parentCtx context.Context, w *Worker, prompt string, maxSteps int) error {
	return a.startBackgroundRun(parentCtx, w, prompt, maxSteps, false, nil)
}

// startBackgroundContinuation runs a send_message follow-up detached from the
// coordinator's turn, exactly like task{async:true}: the turn returns at once,
// the report arrives as a worker notification and wakes the conversation, and
// neither Stop of the turn nor the user's next message cancels the worker.
// The caller holds w.runMu and has admitted the run (SendMessageTool).
func (a *AgentTool) startBackgroundContinuation(parentCtx context.Context, w *Worker, prompt string) error {
	maxSteps := a.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	if a.ParentLoop != nil {
		// Progress belongs to the conversation's current loop (a GUI run builds
		// a fresh loop per turn): live in this run, then through the
		// conversation's background pump once the run ends.
		parent := a.ParentLoop
		w.setState(func(w *Worker) { w.progress = func(ev WorkerProgressEvent) { parent.Emit(ev) } })
	}
	return a.startBackgroundRun(parentCtx, w, prompt, maxSteps, true, nil)
}

// backgroundDelegation reports whether long worker runs must be detached from
// the coordinator's turn: the host wakes the conversation for their reports.
func (a *AgentTool) backgroundDelegation() bool {
	return a != nil && a.ParentLoop != nil && a.ParentLoop.backgroundHandoff()
}

// startBackgroundRun: held=false is a new worker's first run; held=true is a
// continuation whose runMu the caller holds (and whose saved state a failed
// start must not overwrite: the caller restores it). after, when set, runs on
// the finished handoff before delivery (the draft-verify ladder).
func (a *AgentTool) startBackgroundRun(parentCtx context.Context, w *Worker, prompt string, maxSteps int, held bool, after func(context.Context, workerHandoff) workerHandoff) error {
	if w == nil {
		return fmt.Errorf("task: missing background worker")
	}
	mutatingCapable := true
	if w.Loop != nil {
		mutatingCapable = checkpoint.HasCheckpointMutators(w.Loop.registry)
	}
	borrow, err := checkpoint.BorrowInvocation(parentCtx, mutatingCapable)
	if err != nil {
		if !held {
			w.setState(func(w *Worker) {
				w.Status, w.LastError = "failed", workerNotStartedReason(err)
				w.UpdatedAt = time.Now()
			})
		}
		return err
	}
	// Questions of a detached worker go to the conversation, not to the UI
	// run that started it (that run ends long before the worker asks).
	ask := tools.DurableAskChannel(parentCtx)
	timeout := a.workerRunLimit(maxSteps)
	invocation, _ := parentCtx.Value(workerInvocationKey{}).(workerInvocation)
	mutationObserver, _ := parentCtx.Value(workerMutationKey{}).(func(string))
	effectBarrier, _ := parentCtx.Value(workerEffectBarrierKey{}).(func(string))
	// Capture the original session binding while the parent still owns it.
	parent := a.ParentLoop
	var deliver func(context.Context, string)
	var outputSource *tools.Registry
	var outputPersistence tools.OutputPersistence
	if parent != nil {
		deliver = parent.backgroundDelivery(parentCtx)
		outputSource, outputPersistence = parent.registry, parent.toolOutputs
	}
	finishBackground := backgroundRunFrom(parentCtx).start()
	if parent != nil {
		parent.backgroundWorkerStarted()
	}
	go func() {
		defer finishBackground()
		if parent != nil {
			// Runs after delivery: WakeAll sees the last worker finish with
			// its report already in the conversation.
			defer parent.backgroundWorkerFinished()
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		// Usage/cost recorders of the session follow the worker after the
		// coordinator's turn ends (1.0.37: such calls were not recorded).
		ctx = llm.CarryDurableCallSinks(ctx, parentCtx)
		defer borrow.Close()
		ctx = checkpoint.WithoutTurnFallback(borrow.Bind(ctx))
		if invocation.callID != "" || invocation.checks != nil {
			ctx = context.WithValue(ctx, workerInvocationKey{}, workerInvocation{callID: invocation.callID, checks: invocation.checks})
		}
		if mutationObserver != nil {
			ctx = withWorkerMutationObserver(ctx, mutationObserver)
		}
		if effectBarrier != nil {
			ctx = withWorkerEffectBarrier(ctx, effectBarrier)
		}
		if ask != nil {
			ctx = tools.WithAskChannel(ctx, ask)
		}
		var handoff workerHandoff
		var err error
		// Over the worker limit the run first waits for a free slot; the
		// card and the conversation's notices say so (worker_queue.go).
		var waitErr error
		if w.waitingForSlot() && w.registry != nil {
			emit := w.progress
			waitErr = w.registry.waitForSlot(ctx, w, func(running, limit int) {
				slotProgress(emit, w, running, limit, true)
				if parent != nil {
					parent.emitNotice(WorkerQueuedNotice(w.ID, running, limit))
				}
			})
			slotProgress(emit, w, 0, 0, false)
		}
		switch {
		case waitErr != nil:
			if held {
				w.runMu.Unlock()
			}
			handoff, err = prepareWorkerHandoff(w, fmt.Sprintf("%s did not run: %v", w.ID, waitErr)), waitErr
		case held:
			ctx = llm.WithCallReason(ctx, llm.ReasonResume)
			func() {
				defer w.runMu.Unlock()
				handoff, err = runWorkerInvocationHeld(ctx, w, prompt, nil, false)
			}()
		default:
			handoff, err = runWorkerInvocation(ctx, w, prompt, nil)
		}
		err = workerRunLimitError(ctx, err, timeout, w.ID)
		if err == nil && after != nil && !workerPaused(handoff.snapshot.Status) {
			handoff = after(ctx, handoff)
		}
		borrow.Close() // Fn/event drain ended; persistence is outside the turn.
		if err != nil && handoff.report == "" {
			handoff = handoff.withReport(err.Error())
		}
		if deliver != nil || a.ParentLoop != nil {
			if deliver != nil {
				noticeCtx := context.Background()
				if outputPersistence != nil {
					noticeCtx = tools.WithOutputPersistence(noticeCtx, outputPersistence)
				}
				notification := outputSource.ModelResultContentContext(noticeCtx, "task", handoff.result(w, err))
				deliver(workerUIContext(noticeCtx, handoff.uiActivity), notification)
			}
			a.emitPreparedWorkerNotification(handoff)
		}
	}()
	return nil
}

func (a *AgentTool) emitWorkerNotification(w *Worker, text string) {
	if a.ParentLoop == nil || w == nil {
		return
	}
	a.emitPreparedWorkerNotification(prepareWorkerHandoff(w, text))
}

func (a *AgentTool) emitPreparedWorkerNotification(h workerHandoff) {
	if a.ParentLoop == nil {
		return
	}
	a.ParentLoop.Emit(WorkerNotificationEvent{
		WorkerActivity: h.uiActivity,
		Run:            h.snapshot.Runs,
		TaskID:         h.snapshot.ID,
		Agent:          h.snapshot.Agent,
		Status:         h.snapshot.Status,
		Summary:        h.summary,
		Text:           h.notification,
	})
}

// delegationTools are never handed to a worker: they are how the
// coordinator spawns and steers workers, so exposing them to a worker
// would allow unbounded nesting. Stripping them structurally (here,
// not just via spec omission) enforces a depth limit of 1 no matter
// what a sub-agent spec's AllowedTools says — including the inherit
// case, where a naive copy of the base set would otherwise include
// `task` itself.
var delegationTools = map[string]struct{}{
	"task":         {},
	"send_message": {},
	"task_stop":    {},
}

// restrictedRegistry returns a fresh registry containing only
// the tools whose names are in allowed. If allowed is empty,
// the full base registry is returned (a shallow copy). In both
// cases the delegation tools are stripped so a worker can never
// spawn another worker (depth limit 1).
//
// The result is a brand-new *tools.Registry so the parent and
// child have independent tool/discovery state. Functional tools stay inside
// `allowed`; only the bounded immutable output store is shared with the parent.
func restrictedRegistry(base *tools.Registry, allowed []string, deferred ...string) *tools.Registry {
	return restrictedRegistrySharingOutputs(base, base, allowed, deferred...)
}

func restrictedRegistrySharingOutputs(base, outputSource *tools.Registry, allowed []string, deferred ...string) *tools.Registry {
	out := core.NewRegistrySharingOutputs(outputSource)
	inherit := len(allowed) == 0
	_, discoverable := base.Get("tool_search")
	names := append([]string(nil), allowed...)
	if len(names) == 0 {
		names = base.Names()
	}
	sort.Strings(names) // stable prefixes across workers, independent of map order
	lazy := make(map[string]bool, len(deferred))
	for _, name := range deferred {
		lazy[name] = true
	}
	// The loader is scoped to the child registry; adding it never makes a
	// forbidden tool executable or exposes the parent's discovery callbacks.
	search, invoke := false, false
	for _, name := range names {
		if _, blocked := delegationTools[name]; blocked || name == "read_output" {
			continue
		}
		_, ok := base.Get(name)
		if !ok {
			continue
		}
		switch name {
		case "tool_search":
			search = true
			continue
		case invokeToolName:
			invoke = true
			continue
		}
		if err := out.RegisterFrom(base, name); err != nil {
			continue
		}
		if lazy[name] {
			search = true
		}
		// General workers inherit availability, not every full schema. Keep
		// common tools immediately usable and discover optional tools locally.
		// Without discovery, retain the historical eager set to avoid stranding tools.
		if !lazy[name] && (!inherit || !discoverable || isThinCore(name) || base.IsVisible(name)) {
			out.MarkAlwaysOn(name)
		}
	}
	// These tools close over registry state: copying their callbacks would
	// activate the parent, leak forbidden schemas and strand the child.
	if search {
		out.MustRegister(tools.NewToolSearcher(out, nil).Spec())
		out.MarkAlwaysOn("tool_search")
	}
	if invoke {
		out.MustRegister(NewInvokeTool(out).Spec())
		out.MarkAlwaysOn(invokeToolName)
	}
	return out
}

// allowedTools is a tiny helper used by the built-in
// sub-agents list (see builtin.go). It de-duplicates while
// preserving order.
func allowedTools(list ...string) []string {
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, n := range list {
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

// workerRunLimit is a worker run's absolute cap: the configured one (default
// 24 h), or MaxSteps * TimeoutPerStep when that is set and shorter. It was a
// fixed 150 min (30 s x 300 steps) that killed long, healthy builds.
func (a *AgentTool) workerRunLimit(maxSteps int) time.Duration {
	_, limit := WorkerLimits()
	if a != nil && a.TimeoutPerStep > 0 && maxSteps > 0 {
		limit = min(limit, a.TimeoutPerStep*time.Duration(maxSteps))
	}
	return limit
}

// workerRunLimitError names the run-time limit when it ended a worker run.
// Before, the worker just failed with "context deadline exceeded" (audited:
// four runs died at exactly 150.0 min with no hint why).
func workerRunLimitError(ctx context.Context, err error, limit time.Duration, id string) error {
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("SuperCli stopped this worker: its run hit the %d min time limit. Its conversation is kept: send_message to %s continues it (split long waits; process_session wait returns after 15 min). Cause: %w",
		int(limit.Round(time.Minute)/time.Minute), id, err)
}
