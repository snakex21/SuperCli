package webgui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"supercli/internal/agent"
	"supercli/internal/checkpoint"
	"supercli/internal/llm"
	"supercli/internal/storage/session"
	systats "supercli/internal/system/stats"
	"supercli/internal/tools"
)

// errNoActiveProvider is a sentinel, not a sentence: the browser renders it
// from the chat.noProvider catalog key so the notice follows the UI language.
var errNoActiveProvider = errors.New("no active AI provider")

// afterHistoryReadHook (tests only) runs once a resumed run has read its
// saved history and before it becomes the conversation's live loop: the
// window in which a detached loop may still save a worker report itself.
var afterHistoryReadHook func(sessionID string)

// afterLiveAttachHook (tests only) runs once a run became its conversation's
// live loop, before Run commits the prompt.
var afterLiveAttachHook func(sessionID string)

// modelProgressTimer keeps the watchdog's clock injectable without changing
// command deadlines, cancellation, or the production timer's semantics.
type modelProgressTimer struct {
	C     <-chan time.Time
	Stop  func() bool
	Reset func(time.Duration) bool
}

func wallProgressTimer(d time.Duration) modelProgressTimer {
	timer := time.NewTimer(d)
	return modelProgressTimer{C: timer.C, Stop: timer.Stop, Reset: timer.Reset}
}

func (e *Engine) runStream(ctx context.Context, prompt, sessionID, userAddon string, emit func(wireEvent)) error {
	return e.runStreamWithImages(ctx, prompt, sessionID, userAddon, nil, emit)
}

func (e *Engine) runStreamWithImages(ctx context.Context, prompt, sessionID, userAddon string, images []llm.ImageRef, emit func(wireEvent)) (runErr error) {
	// HTTP/phone admission already owns this fence. Direct trusted stream
	// entrypoints need the same protection before any refresh/session startup.
	admission, _ := ctx.Value(hostPowerAdmissionKey{}).(*hostPowerAdmission)
	if admission == nil {
		ctx, admission = e.admitHostPower(ctx)
	}
	defer admission.release()
	ctx, cancelSyncRun := context.WithCancel(ctx)
	defer cancelSyncRun()
	wake := isWakeRun(ctx)
	if wake && strings.TrimSpace(sessionID) == "" {
		return agent.ErrNothingToWake
	}
	// Registered first, so it runs last: after the session gate is released,
	// the finished loop hands its still-running background workers (and
	// their late reports) to the conversation's pump and wake-up scheduler.
	var bg *sessionBackground
	var bgLoop *agent.Loop
	// runExternal is this run's event channel; once the run stops reading it,
	// late worker events left in it are handed to the conversation's pump.
	var runExternal chan agent.Event
	defer func() {
		if bgLoop == nil {
			return
		}
		if bg == nil {
			bgLoop.SetExternalSink(nil)
			return
		}
		bg.attach(bgLoop, true)
		// A background worker that progressed or finished between the run's
		// last read and this hand-off left its events here; dropping them
		// left the worker's card "running" until the next status poll.
		for runExternal != nil {
			select {
			case ev := <-runExternal:
				select {
				case bg.events <- ev:
				default:
				}
			default:
				runExternal = nil
			}
		}
	}()
	var hostPowerLoop *agent.Loop
	var hostPowerErr error
	// Outermost acknowledgement: all session, question, checkpoint and loop
	// cleanup defers below must finish before a countdown can be authorized.
	defer func() {
		if hostPowerLoop != nil {
			hostPowerLoop.FinalizeHostPower(errors.Join(runErr, hostPowerErr, ctx.Err()))
		}
	}()
	var syncedRun *liveSyncRun
	// Registered before all persistence/gate defers: finished means durable.
	defer func() {
		if syncedRun != nil {
			e.syncHub.finish(syncedRun, runErr)
		}
	}()
	// Echo is a deliberate CLI/development provider. It repeats the complete
	// model input verbatim, including private cross-session recall and other
	// internal add-ons. A branded end-user app must never use it as a silent
	// fallback when configuration loading fails.
	_, chatReady := e.ProviderStatus()
	if !chatReady {
		return errNoActiveProvider
	}
	runStarted := time.Now()
	if err := e.refreshLocalContextWindows(ctx); err != nil {
		return fmt.Errorf("refresh context window: %w", err)
	}
	askCh := make(chan tools.AskRequest, 3)
	ctx = tools.WithAskChannel(ctx, askCh)
	activeQuestions := []string{}
	questionDone := make(chan string)
	questionWatchDone := make(chan struct{})
	defer close(questionWatchDone)
	defer func() {
		for _, id := range activeQuestions {
			e.cancelQuestion(id)
		}
	}()
	home := e.runHome(ctx)
	if manager := e.mcpRuntimeFor(home); manager != nil {
		defer manager.Acquire()()
	}
	// A conversation may still be running after the user switched to another
	// project. Admit one run per conversation; release after all saves below.
	if id := strings.TrimSpace(sessionID); id != "" {
		release, claimErr := e.claimSessionRun(ctx, id, sessionRunWait)
		if claimErr != nil {
			return claimErr
		}
		defer release()
	}
	if id := strings.TrimSpace(sessionID); id != "" {
		// This run reads the saved conversation, including every report that
		// detached loops have stored so far.
		e.backgroundFor(id, home).acknowledge()
	}
	initial, writer, sid, err := e.sessionState(ctx, prompt, sessionID, home)
	if err != nil {
		return err
	}
	if id := strings.TrimSpace(sessionID); id != "" {
		// Reports saved between the acknowledgement above and this read are
		// in this run's history too: no automatic turn for them afterwards
		// (audited phantom wake turns with nothing new and a cold cache).
		e.backgroundFor(id, home).acknowledge()
	}
	if hook := afterHistoryReadHook; hook != nil {
		hook(sid)
	}
	// "Approve similar in this session" grants are scoped to this conversation.
	ctx = tools.WithApprovalSession(ctx, sid)
	if strings.TrimSpace(sessionID) == "" {
		release, claimErr := e.claimSessionRun(ctx, sid, 0)
		if claimErr != nil {
			return claimErr
		}
		defer release()
	}
	identity, _ := ctx.Value(syncIdentityKey{}).(syncIdentity)
	runDetails := e.syncRunDetails(sid, home, prompt)
	runDetails.Auto = wake
	syncedRun = e.syncHub.start(sid, prompt, identity, cancelSyncRun, runDetails)
	originalEmit := emit
	var liveData toolDataTracker
	emit = func(ev wireEvent) {
		// Stop may come from a different device while the sender still owns
		// its HTTP stream. Carry the pause on the terminal event as well as
		// run_finished, so transport scheduling cannot restart its queue.
		if ev.Type == "done" || ev.Type == "error" {
			ev.QueuePaused = ctx.Err() != nil || ev.Type == "error"
		}
		ev.At = time.Now().UnixMilli()
		observerEvent := ev
		if len(ev.Images) > 0 {
			observerEvent.Images = make([]string, 0, len(ev.Images))
			for _, path := range ev.Images {
				if token := sessionImagePreviewPath(sid, path); token != "" {
					observerEvent.Images = append(observerEvent.Images, token)
				}
			}
		}
		e.syncHub.event(syncedRun, observerEvent)
		originalEmit(ev)
		// Goal/memory panels in every window follow agent tool writes live.
		if kind := liveData.observe(ev); kind != "" {
			e.syncHub.dataChanged(kind)
		}
	}
	// Cross-session memory is persisted from the already-written transcript,
	// with no summarizer/model call. Do it on every exit: the helper skips
	// empty/meaningless runs, and a local SQLite read+upsert is tiny compared
	// with provider latency.
	// Memory off ([memory] enabled = false etc.) skips the capsule and the
	// cross-session recall below; existing capsules are kept for later.
	memoryOn := e.memoryEnabledAt(home)
	defer func() {
		if !memoryOn {
			return
		}
		memoryCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		e.saveWebSessionCapsule(memoryCtx, sid, home)
	}()
	if strings.TrimSpace(sessionID) == "" {
		// Fresh session: the LLM title summary runs only after this
		// answer has fully streamed AND the session sat idle — the
		// deterministic local title from sessionState covers the gap.
		if needsSessionTitle(prompt) {
			defer e.titles.Schedule(sid, prompt)
		}
	} else {
		// New activity on an existing session: whatever title work is
		// pending or in flight for it is stale — cancel, don't compete
		// with the foreground answer.
		e.titles.Cancel(sid)
	}
	emit(wireEvent{Type: "session", SessionID: sid})
	// OpenCode Go requires one stable routing/cache ID for every conversation.
	// Context propagation keeps this free of extra requests and automatically
	// covers coordinator, compact, navigator, and delegated model calls.
	ctx = llm.WithOpenCodeSession(ctx, sid)

	// A separate lightweight store handle records one row per actual model
	// call. The session writer still owns messages and legacy aggregates.
	// The recorder rides the run context as an llm.CallSink: the single
	// factory-built metered provider reports every call (coordinator
	// steps AND delegated workers) here — no second wrapper.
	var usageStore *session.Store
	assistantSeqBefore := 0
	telemetry := systats.NewMemory()
	if us, openErr := e.sessionStore(); openErr == nil {
		usageStore = us
		assistantSeqBefore, _ = usageStore.LatestMessageSeq(ctx, sid, string(llm.RoleAssistant))
		if sink := e.usageCallSink(usageStore, sid); sink != nil {
			// Durable: background workers of this turn keep recording
			// their usage after the turn ends.
			ctx = llm.WithDurableCallSink(ctx, sink)
		}
	}
	ctx = llm.WithCallSink(ctx, telemetryCallSink(telemetry))
	// Live steps and tokens of this turn for every view ("Running now"),
	// from the same in-memory call reports; nothing is read back.
	ctx = llm.WithCallSink(ctx, func(s llm.CallStat) {
		if !s.Background {
			e.syncHub.usage(syncedRun, s.TokensIn, s.TokensOut)
		}
	})
	lateChanges := &deferredCheckpointChanges{store: usageStore, sessionID: sid}
	var checkpointTurn *checkpoint.Turn
	if manager, openErr := e.checkpointManager(home); openErr == nil {
		// Automatic turns get a checkpoint turn too: a worker they start or
		// continue borrows it, so its file changes have a restore point
		// (without one they used to be refused). Such a record has no user
		// message to rewind to; it is undone by its id.
		checkpointTurn = manager.NewTurn(sid, prompt)
		lateChanges.manager = manager
	} else if !errors.Is(openErr, checkpoint.ErrUnavailable) {
		log.Printf("checkpoint open: %v", openErr)
	}
	loop, err := e.newLoopWithSessionAtUsageInteractive(initial, writer, home, askCh, checkpointTurn, telemetry)
	if err != nil {
		return fmt.Errorf("build loop: %w", err)
	}
	hostPowerLoop = loop
	bg = e.backgroundFor(sid, home)
	bg.attach(loop, false)
	if hook := afterLiveAttachHook; hook != nil {
		hook(sid)
	}
	// Reports earlier loops saved while no request could carry them are
	// named in this run's first coordinator request.
	loop.NoteUnseenWorkerReports(bg.takeUnread())
	bgLoop = loop
	if ask := bg.askChannel(); ask != nil {
		// Workers this run delegates keep asking the conversation after the
		// run has ended (their questions must not hang unread).
		ctx = tools.WithDurableAskChannel(ctx, ask)
	}
	if strings.TrimSpace(sessionID) != "" {
		e.reconcileWorkersIntoRun(ctx, loop, sid)
	}
	// Pull only a few relevant capsules from OTHER conversations. This is a
	// local FTS5 lookup (no model/embedding call), capped to a few hundred
	// tokens so remembering old work does not add perceptible drag.
	recallAddon := ""
	if memoryOn && !wake {
		recallAddon = e.webRelevantSessionMemory(ctx, home, prompt, sid, webSessionRecallTokens)
	}
	combinedAddon := strings.TrimSpace(userAddon)
	if recallAddon != "" {
		if combinedAddon != "" {
			combinedAddon += "\n\n"
		}
		combinedAddon += recallAddon
	}
	if combinedAddon != "" {
		loop.SetNextUserAddon(combinedAddon)
	}
	if len(images) > 0 {
		loop.SetNextUserImages(images)
	}
	// Worker completions, worker-backend fallback notices and draft-verify
	// telemetry are emitted through Loop's external sink rather than the main
	// Run channel. Bridge that sink into the same SSE response so delegations
	// are visible in the transcript and Workers panel.
	external := make(chan agent.Event, 32)
	runExternal = external
	loop.SetExternalSink(external)
	// Not detached on exit: the deferred hand-off above re-points the sink
	// to the conversation's background pump.
	// Fresh project context is collected inside the loop only after the real
	// route needs it. A greeting can still discover tools and promote its route;
	// neither greeting startup nor request acceptance waits for repository I/O.
	if shouldQueuePreflight(initial) {
		loop.SetNextCoordinatorAddonSource(func(runCtx context.Context) string {
			block, tokens := e.preflightBlockAtContext(runCtx, home)
			if block != "" && runCtx.Err() == nil {
				loop.Emit(agent.NoticeEvent{Text: fmt.Sprintf("preflight: repo context ~%d tok (project turn)", tokens)})
			}
			return block
		})
	}
	// GUI writers are already fresh per invocation. Bind the committed prompt
	// inside Run, before its goroutine can invoke any checkpointed tool.
	initiatingReceipt := session.MessageReceipt{}
	loop.SetInvocationPersistence(func(current agent.SessionWriter) agent.SessionWriter {
		return current
	}, func(current agent.SessionWriter) (int, int64) {
		if receipted, ok := current.(interface{ FirstUserReceipt() session.MessageReceipt }); ok {
			receipt := receipted.FirstUserReceipt()
			return receipt.Seq, receipt.ID
		}
		return 0, 0
	}, func(seq int, id int64) {
		initiatingReceipt = session.MessageReceipt{Seq: seq, ID: id}
		if checkpointTurn != nil {
			checkpointTurn.SetUserMessageReceipt(seq, id)
		}
		lateChanges.setUserReceipt(seq, id)
	})
	var ch <-chan agent.Event
	if wake {
		ch, err = loop.RunWake(ctx, false)
	} else {
		ch, err = loop.Run(ctx, prompt)
	}
	// Run synchronously registers the agent root before starting its goroutine.
	// Keep the admission until now: there must never be an empty-root gap.
	// Confirmation is consumed below, only after this handoff is complete.
	admission.release()
	if err != nil {
		return fmt.Errorf("run: %w", err)
	}
	loopClosed := false
	defer func() {
		if !loopClosed {
			cancelSyncRun()
			for range ch {
			}
		}
	}()
	// Run persists the user message synchronously. Refresh the sidebar now,
	// while the model is working, rather than before the write or after its reply.
	activity := wireEvent{Type: "session_activity", SessionID: sid}
	if wake && usageStore != nil {
		// No user message: the live automatic turn starts after saved history.
		activity.UserSeq = wakeActivitySeq(ctx, usageStore.LatestMessageSeq, sid)
	}
	if initiatingReceipt.ID > 0 {
		activity.UserSeq = initiatingReceipt.Seq
		activity.UserMessageID = strconv.FormatInt(initiatingReceipt.ID, 10)
	}
	emit(activity)
	// Provider transports may keep an HTTP connection alive with comment-only
	// heartbeats while producing no model/tool progress. The transport-level
	// idle reader sees those bytes and cannot distinguish that state from a
	// healthy stream, so enforce the configured inactivity limit at the agent
	// event layer too. Tool execution has its own lifetime and can legitimately
	// stay silent longer than a model's idle limit (builds, benchmarks, workers).
	// Suspend this watchdog until all dispatched tools have returned; caller
	// cancellation and any explicit tool deadline remain in force.
	e.mu.RLock()
	progressTimeout := e.cfg.Timeout
	newTimer := e.newProgressTimer
	e.mu.RUnlock()
	if newTimer == nil {
		newTimer = wallProgressTimer
	}
	var progressTimer *modelProgressTimer
	var progressC <-chan time.Time
	activeTools := map[string]struct{}{}
	delegatedWaiting := false
	networkWaiting := false // a model call waits for the network: not inactivity
	modelFinished := false
	if progressTimeout > 0 {
		timer := newTimer(progressTimeout)
		progressTimer = &timer
		progressC = progressTimer.C
		defer progressTimer.Stop()
	}
	resetProgress := func() {
		if progressTimer == nil || len(activeQuestions) > 0 || len(activeTools) > 0 || delegatedWaiting || networkWaiting || modelFinished {
			return
		}
		if !progressTimer.Stop() {
			select {
			case <-progressTimer.C:
			default:
			}
		}
		progressTimer.Reset(progressTimeout)
		progressC = progressTimer.C
	}
	pauseProgress := func() {
		if progressTimer == nil {
			return
		}
		progressC = nil
		if !progressTimer.Stop() {
			select {
			case <-progressTimer.C:
			default:
			}
		}
	}
	coalescer := &messageCoalescer{emit: emit}
	var messageTimer *time.Timer
	var messageTimerC <-chan time.Time
	stopMessageTimer := func() {
		messageTimerC = nil
		if messageTimer == nil {
			return
		}
		if !messageTimer.Stop() {
			select {
			case <-messageTimer.C:
			default:
			}
		}
	}
	flushMessages := func() {
		stopMessageTimer()
		coalescer.Flush()
	}
	send := func(ev wireEvent) {
		started := coalescer.Push(ev)
		if !coalescer.Pending() {
			stopMessageTimer()
			return
		}
		if started {
			if messageTimer == nil {
				messageTimer = time.NewTimer(coalescer.Delay())
			} else {
				messageTimer.Reset(coalescer.Delay())
			}
			messageTimerC = messageTimer.C
		}
	}
	defer flushMessages()
	toolCalls := 0
	toolFailures := 0
	sawVisibleReasoning := false
	turnSaved := false
	terminalUsage := agent.Usage{}
	// Per-turn tool diagnostics: ToolResultEvent carries no tool name, so
	// tool call IDs are paired to names as they stream in. The diag lands
	// in session_turns.tool_diag_json, where a failing run shows its
	// signature (which tool, how often, last message) without a transcript.
	toolNames := map[string]string{}
	var turnDiag session.TurnToolDiag
	recordToolResult := func(ev agent.ToolResultEvent) {
		name := toolNames[ev.ID]
		if ev.Err != nil {
			toolFailures++
			if name == "" {
				name = "?"
			}
			if turnDiag.Failures == nil {
				turnDiag.Failures = map[string]int{}
			}
			turnDiag.Failures[name]++
			if msg := ev.Err.Error(); msg != "" {
				if turnDiag.Messages == nil {
					turnDiag.Messages = map[string]string{}
				}
				turnDiag.Messages[name] = truncateDiag(msg, 200)
			}
			return
		}
		// Stall signature: a search that returns nothing is normal once,
		// a run full of them is a discovery loop (rg-less fallback used to
		// lie about regex queries — this counter is what surfaces that).
		if name == "search_code" && strings.TrimSpace(ev.Output) == "no matches" {
			turnDiag.NoOpSearches++
		}
	}
	var turnFileChanges []checkpoint.FileChange
	var checkpointBinding *session.CheckpointBinding
	finishCheckpoint := func() (string, []checkpoint.FileChange) {
		if checkpointTurn == nil {
			// A terminal done/error event already received the completed
			// checkpoint changes. Channel shutdown must not emit them again as
			// a second standalone file_changes event.
			return "", nil
		}
		turn := checkpointTurn
		checkpointTurn = nil
		finishCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		record, finishErr := turn.CompleteDeferred(finishCtx, func(record *checkpoint.Record, err error) {
			// Records retain the original SID/UserSeq. Late completion must never
			// write through this run's already-closed SSE/coalescer.
			if err != nil {
				log.Printf("checkpoint deferred complete: %v", err)
			}
			lateChanges.complete(record, err)
		})
		completionKey := turn.CompletionKey()
		checkpointBinding = lateChanges.bindCompletion(completionKey)
		if completionKey != "" {
			// A deferred capture still owns accepted work after this stream.
			// It cannot serve as a durable host-power completion receipt.
			hostPowerErr = errors.Join(hostPowerErr, errors.New("checkpoint completion is still pending"))
		}
		if finishErr != nil {
			hostPowerErr = errors.Join(hostPowerErr, fmt.Errorf("checkpoint complete: %w", finishErr))
			log.Printf("checkpoint complete: %v", finishErr)
		}
		if record == nil {
			return "", nil
		}
		turnFileChanges = append([]checkpoint.FileChange(nil), record.Changes...)
		return record.ID, turnFileChanges
	}
	saveTurnSummary := func() {
		if turnSaved || usageStore == nil {
			return
		}
		turns := telemetry.Snapshot()
		calls := telemetry.Calls()
		if len(turns) == 0 && len(calls) == 0 && toolCalls == 0 {
			return
		}
		saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		assistantSeq, seqErr := usageStore.LatestMessageSeq(saveCtx, sid, string(llm.RoleAssistant))
		if seqErr != nil {
			hostPowerErr = errors.Join(hostPowerErr, seqErr)
			log.Printf("web turn summary assistant sequence: session=%q: %v", sid, seqErr)
			return
		}
		// A provider can fail before producing any assistant message. Never
		// attach that failed attempt to (and overwrite) the previous answer.
		if assistantSeq <= assistantSeqBefore {
			return
		}
		// One aggregation of the loop's own telemetry: token fallback and the
		// helper-inference counters read from the same snapshot, so the aux
		// numbers can never come from a second clock.
		total := systats.Sum(turns)
		workerContext := systats.SumWorkerContext(turns, calls)
		turnDiag.Context = systats.SumContextUsage(turns, calls)
		if !workerContext.Empty() {
			turnDiag.WorkerContext = &workerContext
		}
		usage := terminalUsage
		if usage.Input == 0 && usage.Output == 0 {
			usage.Input = total.TokensIn
			usage.Output = total.TokensOut
			usage.Total = usage.Input + usage.Output
		}
		steps := len(turns)
		for _, call := range calls {
			if call.Step > steps {
				steps = call.Step
			}
		}
		failedCalls, canceledCalls, backgroundCalls, helperCalls := summarizeTelemetryCalls(calls)
		storedChanges := make([]session.FileChange, 0, len(turnFileChanges))
		for _, change := range turnFileChanges {
			storedChanges = append(storedChanges, session.FileChange{Path: change.Path, Kind: change.Kind})
		}
		summaryID, saveErr := usageStore.AppendTurnSummaryWithID(saveCtx, session.TurnSummary{
			SessionID: sid, AssistantSeq: assistantSeq, CheckpointBinding: checkpointBinding,
			DurationMS: time.Since(runStarted).Milliseconds(),
			Input:      int64(usage.Input), Output: int64(usage.Output),
			CachedInput: int64(usage.Cached), Reasoning: int64(usage.Reasoning),
			HasCachedInput: usage.Cached > 0, HasReasoning: usage.Reasoning > 0,
			ToolCalls: toolCalls, ToolFailures: toolFailures, Steps: steps,
			ModelCalls: len(calls), FailedCalls: failedCalls, CanceledCalls: canceledCalls,
			BackgroundCalls: backgroundCalls, HelperCalls: helperCalls,
			AuxCalls: total.AuxCalls, AuxUs: total.AuxUs,
			Phases: systats.SumPhases(turns), FileChanges: storedChanges,
			ToolDiag: turnDiag,
		})
		if saveErr != nil {
			// Telemetry must never fail or delay the user's answer/error.
			hostPowerErr = errors.Join(hostPowerErr, saveErr)
			log.Printf("web turn summary: session=%q: %v", sid, saveErr)
			return
		}
		turnSaved = true
		lateChanges.bindSummary(assistantSeq, summaryID)
	}
	// Context cancellation and semantic progress timeouts return before the
	// loop's terminal event can always be observed. Persist whatever completed
	// phase/call data exists so failed runs are not invisible in telemetry.
	defer saveTurnSummary()
	for {
		select {
		case <-ctx.Done():
			// Stop is not the end of the loop's durable writes.
			// Drain its channel until close (the completion signal) so
			// a forced next turn cannot resume a half-saved conversation.
			for ev := range ch {
				if result, ok := ev.(agent.ToolResultEvent); ok {
					recordToolResult(result)
				}
			}
			flushMessages()
			checkpointID, changes := finishCheckpoint()
			if len(changes) > 0 {
				send(wireEvent{Type: "file_changes", CheckpointID: checkpointID, FileChanges: changes})
			}
			loopClosed = true
			return ctx.Err()
		case <-progressC:
			flushMessages()
			checkpointID, changes := finishCheckpoint()
			if len(changes) > 0 {
				send(wireEvent{Type: "file_changes", CheckpointID: checkpointID, FileChanges: changes})
			}
			return fmt.Errorf("provider produced no model progress for %s", progressTimeout)
		case <-messageTimerC:
			messageTimerC = nil
			coalescer.Flush()
		case ev, ok := <-ch:
			if !ok {
				loopClosed = true
				flushMessages()
				checkpointID, changes := finishCheckpoint()
				if len(changes) > 0 {
					send(wireEvent{Type: "file_changes", CheckpointID: checkpointID, FileChanges: changes})
				}
				// Synchronous task completion may enqueue its external marker just
				// before the parent turn closes. Drain what is already available.
				for {
					select {
					case extra := <-external:
						if w, keep := toWireEvent(extra); keep {
							send(w)
						}
					default:
						return nil
					}
				}
			}
			switch event := ev.(type) {
			case agent.DoneEvent, agent.ErrorEvent:
				// Durable checkpoint/telemetry finishing is host work too; the
				// provider has ended and cannot make more model progress.
				modelFinished = true
				pauseProgress()
			case agent.DelegatedWaitEvent:
				delegatedWaiting = event.Waiting
				if delegatedWaiting {
					pauseProgress()
				}
			case agent.NetworkWaitEvent:
				networkWaiting = event.Waiting
				if networkWaiting {
					pauseProgress()
				}
			case agent.ToolCallEvent:
				activeTools[event.ID] = struct{}{}
				pauseProgress()
			case agent.ToolResultEvent:
				delete(activeTools, event.ID)
			}
			resetProgress()
			if _, ok := ev.(agent.ReasoningEvent); ok {
				sawVisibleReasoning = true
			}
			if _, ok := ev.(agent.ToolCallEvent); ok {
				toolCalls++
			}
			if call, ok := ev.(agent.ToolCallEvent); ok {
				toolNames[call.ID] = call.Name
			}
			if result, ok := ev.(agent.ToolResultEvent); ok {
				recordToolResult(result)
			}
			checkpointID := ""
			var fileChanges []checkpoint.FileChange
			_, doneEvent := ev.(agent.DoneEvent)
			_, errorEvent := ev.(agent.ErrorEvent)
			var terminalAt time.Time
			if doneEvent || errorEvent {
				terminalAt = time.Now()
				flushMessages()
				// The model has ended; release the GUI animation/composer before
				// potentially slow checkpoint and telemetry writes. Keep terminal
				// metadata and HTTP EOF after those writes so turns cannot overlap.
				emit(wireEvent{Type: "finishing"})
				agent.TurnTimingf("web: finishing sent", terminalAt)
				checkpointID, fileChanges = finishCheckpoint()
				agent.TurnTimingf("web: checkpoint", terminalAt)
			}
			if done, ok := ev.(agent.DoneEvent); ok {
				terminalUsage = done.Usage
				// The provider reported reasoning tokens but streamed no
				// thinking text. Announce the count only; the front-end turns
				// reasoning_tok into a sentence in the user's UI language.
				// Building that prose here would hardcode one language into a
				// layer that has no string catalog.
				if !sawVisibleReasoning && done.Usage.Reasoning > 0 {
					send(wireEvent{Type: "reasoning", ReasoningTok: done.Usage.Reasoning})
					sawVisibleReasoning = true
				}
				saveTurnSummary()
			}
			if failed, ok := ev.(agent.ErrorEvent); ok {
				terminalUsage = failed.Usage
				if failed.Err != nil {
					hostPowerErr = errors.Join(hostPowerErr, failed.Err)
					turnDiag.Terminal = truncateDiag(failed.Err.Error(), 300)
				}
				saveTurnSummary()
			}
			if !terminalAt.IsZero() {
				agent.TurnTimingf("web: turn summary", terminalAt)
			}
			if w, keep := toWireEvent(ev); keep {
				w.CheckpointID = checkpointID
				w.FileChanges = fileChanges
				send(w)
			}
		case ev := <-external:
			if _, ok := ev.(agent.BackgroundAgentsEvent); ok {
				if bg != nil {
					bg.publishCount()
				}
				continue
			}
			resetProgress()
			if w, keep := toWireEvent(ev); keep {
				send(w)
			}
		case id := <-questionDone:
			e.cancelQuestion(id)
			for i, active := range activeQuestions {
				if active == id {
					activeQuestions = append(activeQuestions[:i], activeQuestions[i+1:]...)
					break
				}
			}
			send(wireEvent{Type: "question_closed", ID: id})
			resetProgress()
		case req := <-askCh:
			select {
			case <-req.Done:
				continue // expired while queued
			default:
			}
			if req.Done != nil {
				go func() {
					select {
					case <-req.Done:
						select {
						case questionDone <- req.ID:
						case <-questionWatchDone:
						}
					case <-questionWatchDone:
					}
				}()
			}
			// Waiting for a human answer is not provider inactivity. Suspend the
			// model-progress watchdog until ask_user completes and the agent emits
			// its tool result / next model event. ask_user has its own much longer
			// interaction timeout and the request context still cancels promptly.
			pauseProgress()
			activeQuestions = append(activeQuestions, req.ID)
			question := e.registerQuestion(req)
			send(wireEvent{Type: "question", Question: &question})
		}
	}
}

// truncateDiag caps a diagnostic string at max runes (with an ellipsis),
// keeping the per-turn diag column compact: the goal is to distinguish
// failure KINDS, not to duplicate the transcript.
func truncateDiag(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
