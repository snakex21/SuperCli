package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

func (a *AgentTool) execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{Err: err}, nil
	}
	var ar agentArgs
	if err := json.Unmarshal(args, &ar); err != nil {
		return tools.Result{Err: fmt.Errorf("task: bad args: %w", err)}, nil
	}
	if ar.Prompt == "" {
		return tools.Result{Err: fmt.Errorf("task: prompt is empty")}, nil
	}
	// advise (Task B) forces the read-only advisor worker regardless of any
	// agent kind the model supplied: a second opinion must never edit files.
	if ar.Advise && a.AdvisorOff {
		return tools.Result{Err: fmt.Errorf("task: the advisor is turned off by the user; decide yourself or ask the user")}, nil
	}
	if ar.Advise {
		ar.Agent = advisorAgentKind
		// Advisor purpose applies even when it shares the worker provider.
		ctx = llm.WithPurpose(ctx, llm.PurposeAdvisor)
	}
	// agent is optional: a bare prompt gets the general worker. This
	// keeps the lean call {"prompt": "..."} valid while still allowing
	// the model to pick a specialised kind when it wants one.
	if ar.Agent == "" {
		ar.Agent = defaultAgentKind
	}
	spec, ok := a.Registry.Get(ar.Agent)
	if !ok {
		return tools.Result{Err: fmt.Errorf("task: unknown agent %q (known: %s)", ar.Agent, strings.Join(a.Registry.Names(), ", "))}, nil
	}

	// The worker limit never refuses a task: over it, the worker waits for a
	// free slot (worker_queue.go).
	if !ar.Advise {
		// The configured worker model, without probing the backend.
		configured := a.WorkerProvider
		if configured == nil {
			configured = a.coordinatorProvider()
		}
		model := llm.ProviderModelName(configured)
		if until, blocked := usageCooldown(model, time.Now()); blocked {
			return tools.Result{Err: fmt.Errorf("task: %s", usageLimitRefusal(model, until, time.Now()))}, nil
		}
	}

	// Fold the optional `expect` into the worker's briefing so its
	// final report is shaped by what the coordinator asked for.
	workerPrompt := ar.Prompt
	if strings.TrimSpace(ar.Expect) != "" {
		workerPrompt += "\n\nYour final report must contain: " + strings.TrimSpace(ar.Expect)
	}
	// Source selection follows the delegated task, not incidental paths listed
	// in the repository preflight appended below.
	sourceTask := workerPrompt
	// Preflight repo context (config preflight_repo): the worker's
	// context is cold, so the repo-state block saves it the initial
	// discovery turns. Rides the briefing (user message) — the
	// worker's system prefix stays stable.
	// Self-contained public-web work does not need a Git snapshot. Inspect the
	// full briefing so project work required by expect retains repo context.
	if (a.PreflightContext != nil || a.Preflight != nil) && !isSelfContainedWebRequest(workerPrompt) {
		var block string
		if a.PreflightContext != nil {
			block = a.PreflightContext(ctx)
		} else {
			block = a.Preflight()
		}
		if block = strings.TrimSpace(block); block != "" {
			workerPrompt += "\n\n" + block
		}
	}
	if err := ctx.Err(); err != nil {
		return tools.Result{Err: err}, nil
	}

	// Decide on the seed messages. When share_context is
	// true and we have a parent loop, copy its visible context
	// (minus the system prompt). Never resurrect cleared/compacted archive rows.
	seed := []llm.Message(nil)
	if ar.ShareContext && a.ParentLoop != nil {
		seed = sharedWorkerSeed(a.ParentLoop.VisibleMessages(), ar.Advise)
	}
	if !ar.ShareContext && !isSelfContainedWebRequest(sourceTask) {
		workerPrompt += a.workerSourceContext(ctx, sourceTask, spec)
	}

	// A role narrows the worker's voice, while selected user instructions
	// remain binding. Pin them now, including for detached background runs.
	system, instructions, instructionsForRun := a.workerInstructions(ctx, spec.System)

	// Step budget: custom specs may set their own. Built-in workers leave it
	// unset so an optional task_max_steps applies uniformly; with none, only
	// the internal crash-safety backstop applies (run_budget.go). Loop
	// detection is how a broken run stops; a budget only pauses it.
	maxSteps := spec.MaxSteps
	if maxSteps <= 0 {
		maxSteps = a.MaxSteps
	}
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}

	// Apply the child timeout. The parent context may also
	// be cancelled, in which case we just propagate.
	childCtx, cancelChild := context.WithTimeout(ctx, a.workerRunLimit(maxSteps))
	defer cancelChild()

	// Token budget: a per-worker cap that stops the child loop as
	// soon as a turn pushes the running total past MaxTokens. Nil
	// when no cap is configured. The partial report is still
	// returned on a budget stop (runWorkerLoop keeps the text).
	var budget CreditTracker
	if a.MaxTokens > 0 {
		budget = newTokenBudget(a.MaxTokens)
	}

	// Resolve the backend before choosing its tool protocol and context scope.
	// Mixed local/cloud setups must not inherit the coordinator's model profile.
	var prov llm.Provider
	if ar.Advise && a.AdvisorProvider != nil {
		prov = a.AdvisorProvider
	} else {
		prov = a.workerProvider(childCtx)
	}
	if err := childCtx.Err(); err != nil {
		return tools.Result{Err: err}, nil
	}
	thin, stable, hoist, baseDir := a.childLoopSettings(prov)
	// Keep optional native schemas out of every code-worker request. Thin
	// workers already advertise them through their existing compact catalog.
	var deferred []string
	if !thin {
		deferred = spec.DeferredTools
	}
	// Worker references must remain readable even without output persistence.
	// The active parent owns the evidence; BaseRegistry may only supply tools.
	outputSource := a.BaseRegistry
	if a.ParentLoop != nil && a.ParentLoop.registry != nil {
		outputSource = a.ParentLoop.registry
	}
	childReg := restrictedRegistrySharingOutputs(a.BaseRegistry, outputSource, spec.AllowedTools, deferred...)
	if thin {
		ensureWorkerDiscovery(childReg)
	}
	contextProvider := ""
	if a.WorkerProvider != nil && prov == a.WorkerProvider {
		contextProvider = a.WorkerContextProvider
	}
	prefillProfiles := a.PrefillProfiles
	var windowFor func(string) int
	var contextWindowFor func(string) ContextWindowResolution
	var scopedContextWindowFor func(string, string) ContextWindowResolution
	var summarizer Summarizer
	var toolOutputs tools.OutputPersistence
	var imageStore imageExternalizer
	var learnLimit func(string, int)
	pruneProtectTokens := 0
	if a.ParentLoop != nil {
		if contextProvider == "" {
			contextProvider = a.ParentLoop.contextProvider
		}
		if prefillProfiles == nil {
			prefillProfiles = a.ParentLoop.prefillProfiles
		}
		windowFor = a.ParentLoop.windowFor
		contextWindowFor = a.ParentLoop.contextWindowFor
		scopedContextWindowFor = a.ParentLoop.scopedWindowFor
		summarizer = a.ParentLoop.summarizer
		toolOutputs = a.ParentLoop.toolOutputs
		// Images go to the parent session's media folder only, so the GUI can
		// preview them; the worker still never writes parent transcript rows.
		imageStore, _ = a.ParentLoop.writer.(imageExternalizer)
		learnLimit = a.ParentLoop.learnLimit
		pruneProtectTokens = a.ParentLoop.pruneProtect
	}

	loop, err := a.NewLoop(LoopConfig{
		Provider:               prov,
		Caps:                   a.Caps,
		Registry:               childReg,
		ToolOutputs:            toolOutputs,
		ImageStore:             imageStore,
		System:                 system,
		UserInstructions:       instructions,
		UserInstructionsForRun: instructionsForRun,
		SkipImplementationHint: spec.SkipImplementationHint,
		MaxSteps:               maxSteps,
		InitialMessages:        seed,
		ThinTools:              thin,
		StableToolset:          stable,
		CatalogHoist:           hoist,
		ReplaceContextTail:     a.ParentLoop != nil && a.ParentLoop.tailReplace,
		BaseDir:                baseDir,
		CreditTracker:          budget,
		WindowFor:              windowFor,
		ContextWindowFor:       contextWindowFor,
		ContextProvider:        contextProvider,
		ScopedContextWindowFor: scopedContextWindowFor,
		Summarizer:             summarizer,
		LearnLimit:             learnLimit,
		PruneProtectTokens:     pruneProtectTokens,
		PrefillProfiles:        prefillProfiles,
		// Workers never route: they run straight on the coordinator
		// path with their restricted tool set. No navigator round-trip.
	})
	if err != nil {
		return tools.Result{Err: fmt.Errorf("task: child loop: %w", err)}, nil
	}
	workers := a.Workers
	if workers == nil {
		workers = NewWorkerRegistry()
		a.Workers = workers
	}
	// Over the worker limit TryAdd registers the worker waiting for a free
	// slot; the coordinator is told so (worker_queue.go).
	// The duplicate check and the registration are one step: parallel
	// identical calls in one response must not both start.
	a.startMu.Lock()
	refusal, similarFact := a.repeatedBrief(ctx, ar.Agent, ar.Prompt)
	if refusal != "" {
		a.startMu.Unlock()
		return tools.Result{Err: fmt.Errorf("task: %s", refusal)}, nil
	}
	withFact := func(r tools.Result) tools.Result {
		if similarFact != "" {
			r.Text = strings.TrimSpace(r.Text) + " <similar-work>" + similarFact + "</similar-work>"
		}
		return r
	}
	w, err := workers.TryAddFor(a.workerProviderName(ar), ar.Agent, ar.Prompt, loop)
	a.startMu.Unlock()
	if err != nil {
		return tools.Result{Err: fmt.Errorf("task: %w", err)}, nil
	}
	effort := a.WorkerReasoningEffort
	if ar.Advise {
		effort = a.AdvisorReasoningEffort
	}
	w.setState(func(w *Worker) { w.reasoningEffort = effort })
	if a.ParentLoop != nil {
		w.progress = func(ev WorkerProgressEvent) { a.ParentLoop.Emit(ev) }
	}
	a.installReview(w)
	// A created worker makes continuation immediately usable, including through
	// the stable dispatcher. Do not spend a discovery round to resume known work.
	a.BaseRegistry.ActivateDiscovered("send_message")
	if a.ParentLoop != nil && a.ParentLoop.registry != nil && a.ParentLoop.registry != a.BaseRegistry {
		a.ParentLoop.registry.ActivateDiscovered("send_message")
	}
	// Telemetry: record the worker's model only when it differs from
	// the coordinator's, so the default single-model summary line is
	// byte-identical to before and draft-verify economics stay
	// measurable once a second backend is in play. Written under the
	// state lock: the worker is already published in the registry, so
	// Snapshot may be reading it concurrently.
	if prov != a.Provider {
		w.setState(func(w *Worker) { w.Model = prov.Name() })
	}
	// Resumable from here on, even if this process ends mid-run.
	// Written under the state lock: the worker is already published and the
	// GUI snapshot reads its conversation id.
	sid := sessionIDOf(a.ParentLoop)
	w.setState(func(w *Worker) { w.sessionID, w.baseDir = sid, baseDir })
	workers.persist(w)
	// Where reports wake the conversation, every delegated run goes to the
	// background: a synchronous worker held the coordinator's turn for its
	// whole run (minutes), the conversation looked busy, and the user's Stop or
	// next message canceled the worker. Advisor calls (a short second opinion
	// the coordinator needs inline) and the draft-verify ladder stay inline.
	if !ar.Async && !ar.Advise && a.backgroundDelegation() {
		ar.Async = true
	}
	if ar.Async {
		// The draft-verify ladder runs in the background too, on the finished
		// draft, before the report is delivered.
		var after func(context.Context, workerHandoff) workerHandoff
		if a.draftVerifyEnabled() && !ar.Advise {
			after = func(runCtx context.Context, draft workerHandoff) workerHandoff {
				return a.runDraftVerify(runCtx, w, ar, workerPrompt, draft, maxSteps)
			}
		}
		if err := a.startBackgroundRun(ctx, w, workerPrompt, maxSteps, false, after); err != nil {
			// Definite, saved state: the worker never started (never a
			// permanent "created"). The tool error tells the coordinator.
			workers.persist(w)
			return tools.Result{Err: fmt.Errorf("task: %s did not start (background checkpoint binding): %w", w.ID, err)}, nil
		}
		if w.waitingForSlot() {
			return withFact(tools.Result{Text: fmt.Sprintf(`<task-notification>
<task-id>%s</task-id>
<agent>%s</agent>
<status>waiting_slot</status>
<summary>%s</summary>
<continuation>Results arrive automatically once it has run. Continue independent work, or end this response to wait. Do not restart this task.</continuation>
</task-notification>`, w.ID, w.Agent, workers.queuedFacts(w))}), nil
		}
		return withFact(tools.Result{Text: fmt.Sprintf(`<task-notification>
<task-id>%s</task-id>
<agent>%s</agent>
<status>running</status>
<summary>%s running in background</summary>
<continuation>Results arrive automatically. Continue independent work, or end this response to wait. Do not restart this task or use its worker ID with read_output; use send_message only for new instructions.</continuation>
</task-notification>`, w.ID, w.Agent, w.Agent)}), nil
	}

	if w.waitingForSlot() {
		// Inline (no background runs here): the call waits for the slot. The
		// coordinator is blocked on this worker, so the queue yields to it.
		if err := workers.waitForSlot(withSlotWaiter(childCtx, CoordinatorNode), w, func(running, limit int) {
			a.ParentLoop.emitNotice(WorkerQueuedNotice(w.ID, running, limit))
		}); err != nil {
			return tools.Result{Err: fmt.Errorf("task: %s did not start: %w", w.ID, err)}, nil
		}
	}
	overLimit := w.takeOverLimitNote()
	handoff, err := runWorkerInvocation(childCtx, w, workerPrompt, nil)
	if ctx.Err() == nil {
		err = workerRunLimitError(childCtx, err, a.workerRunLimit(maxSteps), w.ID)
	}
	if err != nil {
		a.emitPreparedWorkerNotification(handoff)
		return withOverLimitNote(handoff.result(w, err), overLimit), nil
	}
	// Draft-verify ladder: when enabled, the completed worker run above was
	// the DRAFT. The objective sieve + big-model verdict now decide its
	// fate (accept / revise-and-retry / takeover). Disabled or unconfigured
	// = this is a no-op and the worker report returns exactly as before.
	// A read-only advisor call (Task B) never enters the ladder: it makes no
	// changes to sieve or diff, so there is nothing to verify.
	if a.draftVerifyEnabled() && !ar.Advise && !workerPaused(handoff.snapshot.Status) {
		handoff = a.runDraftVerify(childCtx, w, ar, workerPrompt, handoff, maxSteps)
	}
	a.emitPreparedWorkerNotification(handoff)
	return withOverLimitNote(withFact(handoff.result(w, nil)), overLimit), nil
}

// draftVerifyEnabled reports whether the ladder is switched on. Guards every
// entry point so the OFF path stays byte-identical to pre-draft-verify code.
func (a *AgentTool) draftVerifyEnabled() bool {
	return a.DraftVerify != nil && a.DraftVerify.Enabled
}

// runDraftVerify runs the objective sieve and the big-model verdict on the
// worker's draft, looping through bounded REVISE rounds. It returns the text
// the coordinator should relay: the accepted draft, an annotated draft, or a
// TAKEOVER hand-back with the diff + evidence so the coordinator can redo it
// itself. It NEVER errors — a broken verdict falls back safely to TAKEOVER.
func (a *AgentTool) runDraftVerify(ctx context.Context, w *Worker, ar agentArgs, workerPrompt string, draft workerHandoff, maxSteps int) workerHandoff {
	cfg := a.DraftVerify
	dir := a.sandboxRoot()
	maxRounds := cfg.MaxRounds
	if maxRounds <= 0 {
		maxRounds = 2
	}

	tel := draftVerifyTelemetry{Outcome: "ACCEPT"}
	// Snapshot the draft's cost (the first worker run already happened).
	snap := draft.snapshot
	tel.DraftSteps = snap.Steps
	tel.DraftTokIn = snap.TokensIn
	tel.DraftTokOut = snap.TokensOut

	best := draft
	for round := 0; ; round++ {
		tel.Rounds = round + 1
		sieve := cfg.runSieve(ctx, dir)
		if !sieve.Green {
			tel.SieveRed++
		}
		diff := cfg.gatherDiff(ctx, dir)

		v, ok, usage := cfg.requestVerdict(ctx, ar.Prompt, ar.Expect, diff, sieve)
		tel.VerifyTokIn += usage.Input
		tel.VerifyTokOut += usage.Output

		switch {
		case ok && v.Kind == verdictAccept:
			tel.Outcome = "ACCEPT"
			a.emitDraftVerify(tel)
			return best
		case ok && v.Kind == verdictRevise && round < maxRounds:
			instr := reviseInstruction(v.Instruction, sieve)
			revised, err := runWorkerInvocation(ctx, w, instr, nil)
			// Refresh the draft cost snapshot to include the revision run.
			snap = revised.snapshot
			tel.DraftSteps = snap.Steps
			tel.DraftTokIn = snap.TokensIn
			tel.DraftTokOut = snap.TokensOut
			if err == nil && strings.TrimSpace(revised.report) != "" {
				best = revised
			} else {
				// Retain the last report, but do not hide the attempted revision's
				// failure state or evidence behind an older successful snapshot.
				best = revised.withReport(best.report)
			}
			continue
		default:
			// TAKEOVER, or REVISE past the round limit, or a broken/failed
			// verdict: hand back to the coordinator with the evidence so
			// the big model can finish it. This is the safe fallback.
			outcome := "TAKEOVER"
			if ok && v.Kind == verdictRevise {
				outcome = "annotated (round limit)"
			} else if !ok {
				outcome = "TAKEOVER (unparsed verdict)"
			}
			tel.Outcome = outcome
			a.emitDraftVerify(tel)
			return best.withReport(draftVerifyHandback(best.report, diff, sieve, outcome))
		}
	}
}

// reviseInstruction composes the concrete follow-up sent back to the worker on
// a REVISE round: the big model's instruction, plus the red sieve output as
// hard evidence the worker must satisfy.

// workerProviderName is the provider a new worker's model calls go to.
func (a *AgentTool) workerProviderName(ar agentArgs) string {
	if ar.Advise && a.AdvisorProvider != nil {
		return "" // the advisor backend has no configured name here
	}
	if a.WorkerProvider != nil && a.WorkerProviderName != "" {
		return a.WorkerProviderName
	}
	return a.CoordinatorProviderName
}
