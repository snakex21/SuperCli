package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/stats"
)

// stepResult controls the outer run() loop after one provider/tool cycle.
type stepResult int

const (
	stepContinue stepResult = iota // next step
	stepDone                       // DoneEvent already sent
	stepAbort                      // ErrorEvent already sent (or fatal)
)

// runStep executes one agent step: draft → context defense → complete →
// tools → reflection. Mutates totalUsage and reflectionProgress in place.
func (l *Loop) runStep(
	ctx context.Context,
	step int,
	out chan<- Event,
	totalUsage *Usage,
	reflectionProgress *adaptiveReflectionProgress,
	repeatProg *repeatProgress,
	stepLimit int,
) stepResult {
	if err := ctx.Err(); err != nil {
		out <- ErrorEvent{Err: err, Usage: *totalUsage, Steps: step}
		return stepAbort
	}
	background := backgroundRunFrom(ctx)
	l.drainBackgroundMessages(ctx)
	// This step's request carries every report delivered so far.
	l.unseenReports.take() // at the end of this loop's history: carried as-is
	if l.unseenNotices.Swap(0) != 0 {
		l.emitBackgroundAgents()
	}
	if err := l.refreshLiveContextBoundary(ctx, false); err != nil {
		out <- ErrorEvent{Err: fmt.Errorf("refresh live context: %w", err), Usage: *totalUsage, Steps: step}
		return stepAbort
	}
	backgroundRevision := background.revision()
	l.retryDirtyProjection(ctx)
	// 1-based, matching the step numbers the phase telemetry prints.
	l.curStep.Store(int64(step + 1))

	// Phase telemetry: one stats turn per step. All timings are
	// whole-phase time.Since measurements — nothing is measured
	// per-delta, so the streaming hot path stays allocation-free.
	stepStart := time.Now()
	l.statsStartStep(step + 1)

	// F11 draft step: ask the bridge whether
	// this step should get a draft, and if so,
	// call the draft model and inject the plan
	// as a system message. We do this BEFORE
	// the verifier call so the verifier sees
	// the draft on its first turn.
	//
	// upcomingTools is the verifier's planned
	// tool calls from the PREVIOUS step
	// (zero on step 0). The policy uses it to
	// decide CriticalOnly drafts.
	if !l.finalReplyOnly {
		ok, _ := l.draftPolicy.ShouldDraft(step, l.upcomingTools)
		if l.draftBridge != nil && ok {
			l.invokeDraft(ctx, step, out)
		}
	}

	// Context defense before the provider call, cheap first:
	// (1) prune old tool results in place (zero model calls,
	// prune.go), (2) only if the estimate still enters the reserved
	// generation space, fall back to summary compaction.
	prepStart := time.Now()
	l.maybePruneToolResults(ctx, out)
	auxBefore := l.stepAuxWall
	compactReason := ""
	if l.takeServerTruncated() {
		// The server silently cut the previous prompt to fit its n_ctx. Handle
		// it exactly like a provider context-limit rejection: compact completed
		// older turns at the hard threshold (the running user turn is never
		// summarized). When nothing older exists the window guard in
		// completeOnce stops the run instead of sending prompts the server
		// will keep cutting.
		compactReason = serverTruncatedReason
	}
	if !l.maybeModelHandoff(ctx, out) {
		if err := l.maybeAutoCompact(ctx, out, compactReason); err != nil {
			l.statsEndStep(stepStart)
			out <- ErrorEvent{Err: err, Usage: *totalUsage, Steps: step + 1}
			return stepAbort
		}
	}

	// Build tool definitions from visible tools. Non-coordinator routes
	// get only the minimal chatRouteTools set (tool_search + recall) so
	// the model can pull in more when needed; the full tool list is the
	// actual token cost the router avoids.
	//
	// Tools are never taken away from the model mid-run: a counter that
	// disarmed them ended the turn and made the user type "continue".
	toolRequest := l.prepareToolRequest()
	// context_prepare part 1: prune/compact/tool defs. Part 2
	// (provider message assembly) is added inside completeOnce.
	// The auto-compact SUMMARY MODEL CALL is excluded — it is
	// booked as its own model:compact phase (recordAuxWall in
	// maybeAutoCompact), so context_prepare stays pure CLI time.
	prep := time.Since(prepStart) - (l.stepAuxWall - auxBefore)
	if prep < 0 {
		prep = 0
	}
	l.recordWallPhase(stats.PhaseContextPrepare, prep)

	callReason := l.nextCallReason
	if callReason == "" {
		callReason = llm.ReasonUnknown
	}
	// Every continuation must establish its own cause. Nudges, reviews and
	// other host-only transitions safely remain unknown unless marked below.
	l.nextCallReason = llm.ReasonUnknown
	callCtx := llm.WithLogicalCall(ctx, callReason)
	text, toolCalls, usage, err := l.completeWithStreamRetry(callCtx, toolRequest, out)
	_, truncatedToolCalls := err.(*truncatedToolResponseError)
	if err != nil && !truncatedToolCalls {
		retry, compactErr := l.handleContextOverflow(ctx, err, out)
		if compactErr != nil {
			err = compactErr
		} else if retry {
			// Wave 4: provider rejected the context size.
			// The learned limit was persisted and the
			// conversation compacted; retry once. The retry's phase
			// timings accumulate onto this step's (documented in
			// stats.Turn.Phases).
			// The provider owns the earlier slice and may have normalized it
			// before rejection. Only the uncommon retry reprices that same
			// slice; a later registry revision cannot change this request.
			toolRequest.tokens = estimateRequestTokens(nil, toolRequest.defs)
			l.noteDiscardedUsage(usage)
			text, toolCalls, usage, err = l.completeOnce(llm.WithCallReason(callCtx, llm.ReasonContextRetry), toolRequest, out)
			_, truncatedToolCalls = err.(*truncatedToolResponseError)
		}
	}
	// A tool call whose arguments degenerated into whitespace was cancelled
	// before it ran: ask for it again (bounded per Run) instead of ending.
	for err != nil && l.retryRunawayToolCall(ctx, err, out) {
		l.noteDiscardedUsage(usage)
		text, toolCalls, usage, err = l.completeOnce(llm.WithCallReason(callCtx, llm.ReasonTransportRetry), toolRequest, out)
		_, truncatedToolCalls = err.(*truncatedToolResponseError)
	}
	// Still too large after the regular prune/compaction: one emergency
	// prune of every older tool result, then one retry.
	if err != nil && isContextStillTooLarge(err) && ctx.Err() == nil && l.emergencyPrune(ctx, out) > 0 {
		l.noteDiscardedUsage(usage)
		text, toolCalls, usage, err = l.completeOnce(llm.WithCallReason(callCtx, llm.ReasonContextRetry), toolRequest, out)
		_, truncatedToolCalls = err.(*truncatedToolResponseError)
	}
	// Retried attempts of this step were billed too: count them first, then
	// the final attempt (whose numbers the status line shows).
	usageErr := l.recordDiscardedUsage(ctx, totalUsage)
	if recordErr := l.recordStepUsage(ctx, totalUsage, usage); usageErr == nil {
		usageErr = recordErr
	}
	if l.stepUsageObserver != nil {
		l.stepUsageObserver(*totalUsage, step+1)
	}
	if err != nil && !truncatedToolCalls && isContextStillTooLarge(err) {
		// Never end on an empty reply: say what was done and why it stopped.
		out <- MessageEvent{Text: l.contextOverflowAnswer(err)}
	}
	if err != nil && !truncatedToolCalls {
		l.retainInterruptedReply(text)
		l.statsEndStep(stepStart)
		out <- ErrorEvent{Err: err, Usage: *totalUsage, Steps: step + 1}
		return stepAbort
	}
	if usageErr != nil {
		l.statsEndStep(stepStart)
		out <- ErrorEvent{Err: usageErr, Usage: *totalUsage, Steps: step + 1}
		return stepAbort
	}
	truncationAttempt := 0
	if truncatedToolCalls {
		truncationAttempt = step + 1 // conservative bound for callers without progress state
	}
	if repeatProg != nil {
		if truncatedToolCalls {
			repeatProg.truncatedToolResponses++
			truncationAttempt = repeatProg.truncatedToolResponses
		} else {
			repeatProg.truncatedToolResponses = 0
		}
	}
	// Resolve the schema-stable invoke_tool dispatcher before the
	// assistant/tool-result pair enters history. Valid direct calls become
	// ordinary target calls, so verification, error attribution and
	// telemetry all retain the real tool name.
	toolCalls = l.normalizeToolCallNames(toolCalls)
	toolCalls = l.resolveInvokeToolCalls(toolCalls)
	if l.finalReplyOnly {
		// Some weak/local providers may print a tool call even when the request
		// exposes no tools. Never execute it after a completed document create.
		// A deterministic, language-neutral fallback also prevents a third model
		// round when such a provider emitted no user-facing text at all.
		toolCalls = nil
		if !hasVisibleUserReply(text) {
			text = l.finalReplyFallback
			if text == "" {
				text = "✓ Word document ready."
			}
			out <- MessageEvent{Text: text}
		}
	}

	// F11: compute the savings / override signal
	// by comparing the verifier's first text to
	// the draft we injected. Emits DraftUsedEvent
	// with the decision and feeds savings into
	// stats + override sink. Must run AFTER
	// consume() so we have the verifier's text
	// and token counts.
	verifyTokens := 0
	if usage != nil {
		verifyTokens = usage.Output
	}
	if l.draftBridge != nil && l.lastDraftText != "" {
		l.recordDraftOutcome(step, text, verifyTokens, out)
	}
	// A final answer that reports passing checks against the evidence of
	// this Run (or after a stopped edit loop) gets a note. The note is a
	// translated badge under the answer (AnswerNoteEvent, and the message's
	// Origin for the saved transcript); it is never part of the answer text
	// and never model input.
	var answerNotes []llm.AnswerNote
	if len(toolCalls) == 0 && !truncatedToolCalls && hasVisibleUserReply(text) {
		// An answer cut by the output limit after the automatic continuations
		// is shown as possibly incomplete.
		if l.lastReplyCutOff && l.cutOffContinues >= maxCutOffContinues && !inWorkerRun(ctx) {
			answerNotes = append(answerNotes, llm.AnswerNote{Kind: llm.NoteCutOff})
		}
		// Worker reports are evidence for the coordinator, which runs its own
		// checks; the note is for the answer a person reads.
		if !inWorkerRun(ctx) {
			if note := l.verificationClaimNote(text); note != nil {
				answerNotes = append(answerNotes, *note)
			}
		}
		if repeats := l.checkCycles.takeStopRepeats(); repeats > 0 {
			answerNotes = append(answerNotes, llm.AnswerNote{Kind: llm.NoteCheckCycleStop, Detail: strconv.Itoa(repeats)})
		}
		for _, note := range answerNotes {
			out <- AnswerNoteEvent{Kind: note.Kind, Detail: note.Detail}
		}
	}

	// Build the assistant message and append it to history.
	// Two views: the in-memory history that drives the NEXT
	// provider request keeps only the final answer (reasoning
	// blocks stripped, per Qwen/DeepSeek convention — prior-turn
	// chain-of-thought is not context and re-sending it bloats
	// every subsequent turn). The persisted copy keeps the full
	// text with <thinking> so the UI can replay it. Stripping here
	// (at append time), not in-flight, keeps the cacheable prefix
	// deterministic: the history bytes never change afterwards.
	assistant := llm.Message{Role: llm.RoleAssistant, Origin: &llm.ContextOrigin{Source: llm.SourceModel, Notes: answerNotes}}
	for i, block := range l.nativeReasoning {
		copy := *block
		if usage != nil && usage.Reasoning > 0 {
			copy.Tokens = usage.Reasoning / len(l.nativeReasoning)
			if i == 0 {
				copy.Tokens += usage.Reasoning % len(l.nativeReasoning)
			}
		}
		assistant.Parts = append(assistant.Parts, llm.ContentPart{Type: llm.PartTypeReasoning, Reasoning: &copy})
	}
	if text != "" {
		assistant.Parts = append(assistant.Parts, llm.ContentPart{Type: llm.PartTypeText, Text: text})
	}
	for _, tc := range toolCalls {
		args := historySafeToolArguments(tc.Arguments)
		if truncatedToolCalls {
			// The call is rejected, never executed: keep a short stub instead
			// of the (often huge, degenerate) raw arguments, so they are not
			// replayed to the model on every later request or stored.
			args = rejectedToolArgumentsStub(tc.Arguments)
		}
		assistant.ToolCalls = append(assistant.ToolCalls, llm.ToolCall{
			ID: tc.ID, Name: tc.Name, Arguments: args,
		})
	}
	if len(assistant.ToolCalls) > 0 {
		// Other loops' reports to this conversation wait until the results
		// below are saved (closed after the batch and at the end of the run).
		l.openToolBatchGate()
	}
	l.persist(ctx, assistant)
	// The full UI copy is already persisted. Only explicit legacy opt-in
	// retains reasoning separately for the next request tail.
	thinking, plain := captureThinkingFromMessage(assistant)
	if len(l.nativeReasoning) > 0 {
		l.lastThinking = "" // never duplicate native state as a prompt instruction
	} else if l.keepThinking && thinking != "" {
		l.lastThinking = thinking
	}
	l.Messages = append(l.Messages, plain)
	l.recordContextAddition(plain)

	// F14: budget-based eviction. After every step we
	// look at the visible token estimate; if it
	// exceeds 80% of the F7 per-session cap, the
	// oldest non-system messages get hidden from the
	// next provider call. Persisted and searchable
	// copies stay intact; only the provider's view
	// is trimmed.
	l.EvictForBudget(ctx, out)

	// F11: capture the names of the tool calls the
	// verifier is about to make so the NEXT
	// iteration's draft policy can decide
	// CriticalOnly. Empty when the model emitted
	// no tool calls (text-only step).
	l.upcomingTools = nil
	for _, tc := range toolCalls {
		l.upcomingTools = append(l.upcomingTools, tc.Name)
	}

	// Tool-calls-per-step is THE parallelism-worthiness metric:
	// count the raw batch size (duplicates included) plus the
	// unique tool names for the per-turn report.
	if l.stats != nil && len(toolCalls) > 0 {
		l.stats.RecordToolCalls(len(toolCalls))
		// A dispatched call is recorded under its TARGET name above, which
		// is what verification and error attribution need — but it also
		// erases the fact that invoke_tool got it there. Name the
		// dispatcher too, so the turn log shows both. upcomingTools itself
		// stays untouched: the draft policy reasons about real tools.
		names := l.upcomingTools
		if l.invokeDispatchStep > 0 {
			names = append(append([]string{}, names...), invokeToolName)
		}
		l.stats.RecordTools(names)
	}

	if len(toolCalls) == 0 {
		// Turn-end timing (debug): from the end of the model's stream.
		streamEnd := time.Now()
		l.drainBackgroundMessages(ctx)
		if l.backgroundHandoff() {
			// A host wake-up scheduler owns late reports: end this turn now so
			// the user can keep talking while workers run; each report starts
			// an automatic turn (background_wake.go) instead of blocking here.
			background = nil
			if n := l.backgroundActive.Load(); n > 0 {
				out <- NoticeEvent{Text: fmt.Sprintf("%d background agent(s) still running; their results will start an automatic turn.", n)}
			}
		}
		delegatedWaiting := false
		resume, waitErr := background.wait(ctx, backgroundRevision, func() {
			delegatedWaiting = true
			out <- DelegatedWaitEvent{Waiting: true}
			out <- NoticeEvent{Text: "Waiting for delegated tasks to finish; their results will be handled automatically."}
		})
		if delegatedWaiting {
			out <- DelegatedWaitEvent{Waiting: false}
		}
		if waitErr != nil {
			l.statsEndStep(stepStart)
			out <- ErrorEvent{Err: waitErr, Usage: *totalUsage, Steps: step + 1}
			return stepAbort
		}
		if resume {
			l.drainBackgroundMessages(ctx)
			l.nextCallReason = llm.ReasonWorkerDelivery
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// A user may have typed while this provider call was running. Treat
		// that as the next user turn instead of completing the Run and making
		// them wait/re-submit. Draining here is a safe history boundary: the
		// assistant message above is already complete and persisted.
		if l.drainInterjections(ctx, out, step+1 < stepLimit, false) > 0 {
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// A reply cut by the output limit is not an answer: ask the model to
		// continue where it stopped (bounded per Run), never end the turn on it.
		if l.lastReplyCutOff && l.cutOffContinues < maxCutOffContinues && step+1 < stepLimit {
			l.cutOffContinues++
			sys := llm.Message{
				Role: llm.RoleSystem,
				Content: "[continue] Your previous reply was cut off by the output limit. Continue exactly where it stopped, " +
					"without repeating what you already wrote. If work remains, keep working with tools.",
			}
			l.Messages = append(l.Messages, sys)
			l.persist(ctx, sys)
			out <- NoticeEvent{Text: fmt.Sprintf("reply cut off by the output limit: continuing automatically (%d/%d)", l.cutOffContinues, maxCutOffContinues)}
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// A reply with nothing for the user (no text: only reasoning, or
		// nothing at all) and no tool results to summarize gets one more
		// request before the turn may end with a notice.
		if !hasVisibleUserReply(text) && !messagesHaveRecentToolResult(l.Messages) && l.emptyReplyNudges == 0 && step+1 < stepLimit {
			l.emptyReplyNudges++
			sys := llm.Message{
				Role: llm.RoleSystem,
				Content: "[reply required] Your last reply contained no answer (only reasoning or nothing). " +
					"Continue the task: call the tools you need, or answer the user now in their language. Never end with an empty reply.",
			}
			l.Messages = append(l.Messages, sys)
			l.persist(ctx, sys)
			out <- NoticeEvent{Text: "empty reply: asking the model to continue (1/1)"}
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// Empty final reply after tools is a product failure: the user asked
		// a question, tools ran, and nothing was said. Force one more turn
		// with a system instruction (no tool_search required). Once per Run.
		if !hasVisibleUserReply(text) && messagesHaveRecentToolResult(l.Messages) {
			const maxEmptyReplyNudges = 2
			if l.emptyReplyNudges >= maxEmptyReplyNudges {
				l.statsEndStep(stepStart)
				out <- ErrorEvent{
					Err:   fmt.Errorf("provider returned an empty user-facing reply after tools %d times", maxEmptyReplyNudges),
					Usage: *totalUsage, Steps: step + 1,
				}
				return stepAbort
			}
			l.emptyReplyNudges++
			sys := llm.Message{
				Role: llm.RoleSystem,
				Content: "[reply required] You used tools and returned an empty message. " +
					"Answer the user now in their language with a clear, useful summary of the tool results. " +
					"Do not call tools unless the answer is still impossible. Never end with an empty reply.",
			}
			l.Messages = append(l.Messages, sys)
			l.persist(ctx, sys)
			out <- NoticeEvent{Text: fmt.Sprintf("empty reply after tools: forcing a user-facing answer (%d/%d)", l.emptyReplyNudges, maxEmptyReplyNudges)}
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// A coordinator that answers nothing at all (no text, only reasoning,
		// no tools) must not leave the user staring at an empty turn: say so.
		if !hasVisibleUserReply(text) && !messagesHaveRecentToolResult(l.Messages) && !inWorkerRun(ctx) && l.hasDelegationTools() {
			out <- NoticeEvent{Text: EmptyReplyNotice}
		}
		// F9 Sisyphus: when ultrawork is on AND
		// the active /goal still has unfinished
		// tasks, re-prompt the model instead of
		// emitting DoneEvent. Keep only the latest reminder
		// in the request tail; it must not become a permanent
		// instruction in subsequent user turns.
		if l.ultraworkMode && l.ultraworkSisyphus != nil {
			if should, msg := l.ultraworkSisyphus.ShouldContinue(ctx); should {
				l.ultraworkReminder = msg
				// SisyphusEvent uses a separate Hit
				// counter (1-indexed) so the TUI can
				// label it "Sisyphus #1/3" without
				// confusing it with the F5 reflection
				// step.
				out <- SisyphusEvent{
					Step: step + 1,
					Hit:  sisyphusHitFromMessage(msg),
					Text: msg,
				}
				l.statsEndStep(stepStart)
				return stepContinue
			}
		}
		if l.drainInterjections(ctx, out, step+1 < stepLimit, true) > 0 {
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// Completion check: once per Run, a multi-file edit or a reply that
		// says work is unfinished gets one more pass to find and finish
		// leftovers (or report exactly what is blocked) before it completes.
		TurnTimingf("agent: background, interjections", streamEnd)
		if l.completionCheck && l.runCompletionCheck(ctx, out, text, step+1 < stepLimit) {
			l.statsEndStep(stepStart)
			return stepContinue
		}
		TurnTimingf("agent: completion check", streamEnd)
		// Post-work review (config review_model): a file-changing Run gets
		// one tool-free verdict before it completes; revise/takeover notes go
		// back to the main model for another pass (capped per Run).
		if l.reviewCfg != nil && l.runPostReview(ctx, out, totalUsage, step+1 < stepLimit) {
			l.statsEndStep(stepStart)
			return stepContinue
		}
		// Once a user-facing answer has resolved the tool chain, persist the
		// smaller provider projection. The lossless transcript remains intact
		// and searchable, while reopening this session no longer reloads every
		// historical tool envelope into the model context.
		TurnTimingf("agent: post review", streamEnd)
		l.persistCompletedProjection(ctx)
		TurnTimingf("agent: saved projection", streamEnd)
		l.statsEndStep(stepStart)
		if err := ctx.Err(); err != nil {
			out <- ErrorEvent{Err: err, Usage: *totalUsage, Steps: step + 1}
			return stepAbort
		}
		l.hostPowerSuccessCandidate(ctx)
		TurnTimingf("agent: done event", streamEnd)
		out <- DoneEvent{Model: l.modelID, Usage: *totalUsage, Steps: step + 1, GenerationTokens: l.generationTokens, GenerationDuration: l.generationDuration}
		return stepDone
	}

	// From this point the continuation follows an actual result batch,
	// including explicit rejection results for truncated tool calls. Human or
	// worker steering delivered later can provide a more immediate cause.
	l.nextCallReason = llm.ReasonToolResults
	if truncatedToolCalls {
		// Every call in the incomplete response is rejected, even if one has
		// valid JSON. Persist one result per ID without running repair/Execute,
		// so the next request retains a complete assistant/tool exchange.
		for _, tc := range toolCalls {
			out <- ToolCallEvent{ID: tc.ID, Name: tc.Name, Args: rejectedToolArgumentsStub(tc.Arguments)}
			out <- ToolResultEvent{ID: tc.ID, Err: fmt.Errorf("%s", truncatedToolCallMessage)}
			result := llm.Message{Role: llm.RoleTool, ToolCallID: tc.ID, Name: tc.Name, Content: truncatedToolCallMessage}
			l.Messages = append(l.Messages, result)
			l.persist(ctx, result)
		}
		l.drainBackgroundMessages(ctx)
		if l.drainInterjections(ctx, out, step+1 < stepLimit, false) > 0 {
			truncationAttempt = 0
			if repeatProg != nil {
				*repeatProg = repeatProgress{}
			}
		}
		l.statsEndStep(stepStart)
		if truncationAttempt > maxToolFormatRetries {
			out <- ErrorEvent{
				Err:   fmt.Errorf("agent: output token limit prevented tool execution after %d attempts", truncationAttempt),
				Usage: *totalUsage, Steps: step + 1,
			}
			return stepAbort
		}
		return stepContinue
	}

	toolStart := time.Now()
	toolsOK, toolOutcomes := l.invokeToolCalls(ctx, toolCalls, out)
	l.closeToolBatchGate()
	l.markLiveContextAfterTools(toolCalls, toolOutcomes)
	l.recordWallPhase(stats.PhaseToolExecution, time.Since(toolStart))
	if !toolsOK {
		l.statsEndStep(stepStart)
		return stepAbort
	}
	// The entire batch now has results, including calls skipped after cancel.
	// Stop before reflection, steering or another provider request.
	if err := ctx.Err(); err != nil {
		l.statsEndStep(stepStart)
		out <- ErrorEvent{Err: err, Usage: *totalUsage, Steps: step + 1}
		return stepAbort
	}
	l.drainBackgroundMessages(ctx)
	l.learnWorkflowTools(toolCalls, toolOutcomes)
	l.continueWithDiscoveredTools(ctx, toolCalls, toolOutcomes)
	toolFailures := countFailures(toolOutcomes)
	// User steering starts fresh progress accounting before any loop verdict.
	interjections := l.drainInterjections(ctx, out, step+1 < stepLimit, false)
	if interjections > 0 {
		if repeatProg != nil {
			*repeatProg = repeatProgress{}
		}
		if reflectionProgress != nil {
			*reflectionProgress = adaptiveReflectionProgress{}
		}
	}
	if interjections > 0 {
		l.loopWin.reset()
	}
	l.loopWin.observe(toolCalls, toolOutcomes, toolResultTexts(l.Messages, toolCalls), l.runMutations.Load())
	if what := l.loopWin.verdict(); what != "" {
		l.statsEndStep(stepStart)
		out <- ErrorEvent{Err: &LoopError{What: what}, Usage: *totalUsage, Steps: step + 1}
		return stepAbort
	}
	warnInjected := false
	if warn := l.noteSleepPolling(toolCalls); warn != "" {
		msg := llm.Message{Role: llm.RoleSystem, Content: warn}
		l.Messages = append(l.Messages, msg)
		l.persist(ctx, msg)
		out <- NoticeEvent{Text: SleepPollNotice}
	}
	if repeatProg != nil {
		repeatProg.syncSourceEpoch(l.sourceEvidenceEpoch)
		switch repeatProg.observe(toolCalls, toolOutcomes) {
		case repeatWarn:
			l.alert.note("loop warning")
			warnInjected = true
			// Repeated evidence can survive changing arguments or ranges.
			// Give specific advice and keep the model's tools available.
			warn := llm.Message{
				Role:    llm.RoleSystem,
				Content: repeatProg.warningText(),
			}
			l.Messages = append(l.Messages, warn)
			l.persist(ctx, warn)
			out <- NoticeEvent{Text: "repeated tool evidence: loop warning injected"}
		case repeatAbort:
			// Report the actual no-progress condition, including cycles of
			// different reads. Retain the partial work without claiming Done.
			l.statsEndStep(stepStart)
			out <- ErrorEvent{
				Err:   &LoopError{Text: repeatProg.repeatAbortText()},
				Usage: *totalUsage,
				Steps: step + 1,
			}
			return stepAbort
		}
	}
	// A worker whose file changes keep failing the same way: when the
	// environment refuses them (typed permission/sandbox errors) it stops
	// with one clear report; any other repeated failure pauses it for the
	// coordinator with the evidence, tools and context kept.
	if count, tool, sample, refused, due := l.deadEnd.due(); due && inWorkerRun(ctx) && !refused {
		l.statsEndStep(stepStart)
		out <- ErrorEvent{
			Err:   &LoopError{What: fmt.Sprintf("%d file changes in a row failed with the same kind of error (last: %s: %s)", count, tool, headRunes(strings.Join(strings.Fields(sample), " "), 200))},
			Usage: *totalUsage,
			Steps: step + 1,
		}
		return stepAbort
	} else if due && inWorkerRun(ctx) {
		stopText := fmt.Sprintf(deadEndStopText, count)
		sys := llm.Message{
			Role: llm.RoleSystem,
			Content: "[dead end] " + stopText + " Last failure (" + tool + "): " + sample + " " +
				"Stop now. Report to the coordinator: which file changes failed, this exact error, its likely cause, " +
				"and what you finished before. Do not try other ways to write the same files.",
		}
		l.Messages = append(l.Messages, sys)
		l.persist(ctx, sys)
		out <- NoticeEvent{Text: stopText}
		l.finalReplyOnly = true
		l.finalReplyFallback = stopText + " Last error (" + tool + "): " + sample
		l.statsEndStep(stepStart)
		return stepContinue
	}
	// Edits keep returning to versions that already failed the same check.
	// A worker is paused for the coordinator with the evidence (tools and
	// context kept); a run with the user present asks the user.
	if repeats, due := l.checkCycles.stopDue(); due && inWorkerRun(ctx) {
		l.checkCycles.takeStopRepeats()
		l.statsEndStep(stepStart)
		out <- ErrorEvent{
			Err:   &LoopError{What: fmt.Sprintf("the edited files went back %d times to a version that had already failed the same check with the same output", repeats)},
			Usage: *totalUsage,
			Steps: step + 1,
		}
		return stepAbort
	} else if due {
		stopText := fmt.Sprintf(checkCycleStopText, repeats)
		sys := llm.Message{
			Role: llm.RoleSystem,
			Content: "[edit loop] " + stopText + " Stop editing. Tell the user which versions you tried " +
				"and the exact failing check output; if specific requirements conflict, name them. Ask how to proceed.",
		}
		l.Messages = append(l.Messages, sys)
		l.persist(ctx, sys)
		out <- NoticeEvent{Text: stopText}
		l.finalReplyOnly = true
		l.finalReplyFallback = stopText
		l.statsEndStep(stepStart)
		return stepContinue
	}
	if interjections == 0 {
		if fallback, ok := standaloneDocxMutationFinalReply(toolCalls, toolOutcomes); ok {
			l.finalReplyOnly = true
			l.finalReplyFallback = fallback
			// This create already fulfilled the request. Reflection here would add
			// another hidden model call and can only tempt the model to redo work.
			l.statsEndStep(stepStart)
			return stepContinue
		}
	}

	// F5.a: default to signal-driven reflection. A healthy run pays no
	// auxiliary inference merely because it crossed an arbitrary step
	// number. Explicit fixed intervals remain available to embedders and
	// users who set reflect_every=N.
	reason := ""
	if l.adaptiveReflect {
		reason = reflectionProgress.observe(step+1, stepLimit, toolCalls, toolFailures)
	} else if l.reflectEvery > 0 && (step+1)%l.reflectEvery == 0 {
		reason = "fixed_interval"
	}
	if reason != "" {
		if reason == "repeated_tool_batch" && (warnInjected || (repeatProg != nil && repeatProg.unchanged.seen != nil)) {
			// Known read/check outputs already have deterministic comparison:
			// changed output is progress, unchanged output gets a factual loop
			// hint. Neither needs an extra model call to inspect the same data.
			// Failure and explicit fixed-interval reflection remain unchanged.
			reflectionProgress.reset()
		} else {
			l.runReflection(ctx, step+1, reason, out)
			reflectionProgress.reset()
		}
	}

	l.statsEndStep(stepStart)
	return stepContinue
}

const truncatedToolCallMessage = badToolCallMarker + "response reached the output token limit; no tools were executed. Reissue with complete arguments."
