package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"supercli/internal/system/cmdhistory"
	"sync"
	"time"

	"supercli/internal/llm"
	"supercli/internal/tools"
	"supercli/internal/tools/core"
)

// toolResult is the internal envelope for a single tool execution.
type toolResult struct {
	followUps []llm.Message
	fatal     bool
	failed    bool
	// inert: the call succeeded but changed nothing that did not already
	// exist. Kept apart from failed — the model is told the truth (it
	// worked) while progress accounting refuses to bank it.
	inert         bool
	err           error
	observation   toolObservation
	source        []sourceRow
	sourcePartial bool
}

// invokeToolCalls runs the model's tool-call batch and appends the matching
// tool-result messages to history. Most tools are executed sequentially to
// avoid surprising write conflicts. A batch made only of the coordinator's
// task calls and send_message calls to distinct workers can run concurrently:
// each worker owns an isolated loop/context. Parallel execution is gated by
// taskParallel — on a single local GPU the workers serialize on one server
// slot anyway (N× wall time) and interleaved contexts thrash the KV cache,
// so local backends default to sequential; cloud backends run parallel.
//
// The second return is the per-call verdict, index-aligned with toolCalls, so
// progress accounting can judge each call on its own merits.
func (l *Loop) invokeToolCalls(ctx context.Context, toolCalls []llm.ToolCall, out chan<- Event) (bool, []callOutcome) {
	var messages toolBatchMessages
	defer messages.flush(l, ctx)
	return l.invokeToolCallsBatch(ctx, toolCalls, out, &messages)
}

// toolBatchMessages keeps every protocol result immediately after the assistant
// batch. Auxiliary image carriers follow the entire batch, including scheduling
// waves: interleaving a user carrier with results makes strict provider repair
// discard all later calls/results. Persistence must use this same ordering.
type toolBatchMessages struct {
	auxiliary []llm.Message
	// Placeholder adapters change execution names, not the already persisted
	// assistant call. Keep result labels paired with that original protocol.
	placeholderNames map[string]string
}

func (b *toolBatchMessages) append(l *Loop, ctx context.Context, followUps []llm.Message) {
	for _, m := range followUps {
		var uiActivity json.RawMessage
		var toolPreviews []string
		if m.Origin != nil {
			uiActivity = m.Origin.WorkerActivity
			toolPreviews = m.Origin.ToolPreviews
		}
		source := llm.SourceToolResult
		if m.Role == llm.RoleTool && (m.Name == "task" || m.Name == "send_message") {
			source = llm.SourceTaskResult
		}
		m.Origin = &llm.ContextOrigin{Source: source}
		if m.Role != llm.RoleTool {
			b.auxiliary = append(b.auxiliary, m)
			continue
		}
		if name, ok := b.placeholderNames[m.ToolCallID]; ok {
			m.Name = name
		}
		l.Messages = append(l.Messages, m)
		l.recordContextAddition(m)
		transcript := m
		if source == llm.SourceTaskResult && len(uiActivity) > 0 {
			transcript.Origin = &llm.ContextOrigin{Source: source, WorkerActivity: uiActivity}
		}
		if source == llm.SourceToolResult && len(toolPreviews) > 0 {
			transcript.Origin = &llm.ContextOrigin{Source: source, ToolPreviews: toolPreviews}
		}
		l.persist(ctx, transcript)
	}
}

func (b *toolBatchMessages) flush(l *Loop, ctx context.Context) {
	for _, m := range b.auxiliary {
		l.Messages = append(l.Messages, m)
		l.recordContextAddition(m)
		l.persist(ctx, m)
	}
}

func (l *Loop) invokeToolCallsBatch(ctx context.Context, toolCalls []llm.ToolCall, out chan<- Event, messages *toolBatchMessages) (bool, []callOutcome) {
	// Rewrite Zen-gate placeholders (bash/read) to SuperCli's real tools
	// BEFORE any registry lookup, so allReadOnlyCalls / toolConflictWaves
	// / dispatch all see names that actually exist.
	toolCalls = l.rewritePlaceholderToolCalls(toolCalls, messages)
	// Independent reads do not touch the model backend and cannot conflict
	// with one another. Run them concurrently on both local and cloud setups;
	// the results are still appended in call order for a stable prompt.
	if len(toolCalls) > 1 && l.allReadOnlyCalls(toolCalls) {
		return l.invokeCallsParallelBatch(ctx, toolCalls, out, messages)
	}
	if len(toolCalls) > 1 && allTaskCalls(toolCalls) && l.taskParallel {
		if l.taskParallelWarnLocal && !l.taskParallelWarned {
			l.taskParallelWarned = true
			out <- NoticeEvent{Text: fmt.Sprintf(
				"running %d task workers in parallel on a local backend — they serialize on one GPU slot (~%d× time) and thrash each other's KV cache; set task_parallel = false for sequential",
				len(toolCalls), len(toolCalls))}
		}
		return l.invokeCallsParallelBatch(ctx, toolCalls, out, messages)
	}
	if waves, ok := l.toolConflictWavesContext(ctx, toolCalls); ok {
		if len(waves) == 1 {
			return l.invokeCallsParallelBatch(ctx, toolCalls, out, messages)
		}
		outcomes := make([]callOutcome, 0, len(toolCalls))
		for index, wave := range waves {
			var waveOK bool
			var waveOutcomes []callOutcome
			if len(wave) > 1 && index == 0 {
				waveOK, waveOutcomes = l.invokeCallsParallelBatch(ctx, wave, out, messages)
			} else if len(wave) > 1 {
				// Earlier waves may move files or change link targets. Recheck the
				// smaller batch against the current filesystem before parallel work.
				waveOK, waveOutcomes = l.invokeToolCallsBatch(ctx, wave, out, messages)
			} else {
				waveOK, waveOutcomes = l.invokeToolCallsSequentialBatch(ctx, wave, out, messages)
			}
			outcomes = append(outcomes, waveOutcomes...)
			if !waveOK {
				return false, outcomes
			}
		}
		return true, outcomes
	}

	return l.invokeToolCallRuns(ctx, toolCalls, out, messages)
}

func (l *Loop) invokeToolCallsSequential(ctx context.Context, toolCalls []llm.ToolCall, out chan<- Event) (bool, []callOutcome) {
	var messages toolBatchMessages
	defer messages.flush(l, ctx)
	return l.invokeToolCallsSequentialBatch(ctx, toolCalls, out, &messages)
}

func (l *Loop) invokeToolCallsSequentialBatch(ctx context.Context, toolCalls []llm.ToolCall, out chan<- Event, messages *toolBatchMessages) (bool, []callOutcome) {
	outcomes := make([]callOutcome, len(toolCalls))
	for i, tc := range toolCalls {
		ev := l.invoke(ctx, tc, out)
		outcomes[i] = callOutcome{failed: ev.failed, inert: ev.inert, observation: ev.observation, source: ev.source, sourcePartial: ev.sourcePartial}
		messages.append(l, ctx, ev.followUps)
		if ev.fatal {
			out <- ErrorEvent{Err: ev.err}
			return false, outcomes
		}
	}
	return true, outcomes
}

// rewritePlaceholderToolCalls maps every Zen-gate placeholder call in the
// batch onto SuperCli's real tool (and adapted args). Idempotent.
func (l *Loop) rewritePlaceholderToolCalls(toolCalls []llm.ToolCall, messages *toolBatchMessages) []llm.ToolCall {
	for i := range toolCalls {
		original := toolCalls[i]
		toolCalls[i] = l.rewritePlaceholderToolCall(original)
		if toolCalls[i].Name != original.Name {
			if messages.placeholderNames == nil {
				messages.placeholderNames = make(map[string]string)
			}
			messages.placeholderNames[original.ID] = original.Name
		}
	}
	return toolCalls
}

func (l *Loop) rewritePlaceholderToolCall(tc llm.ToolCall) llm.ToolCall {
	// A real registered bash/read (including an extension) owns its schema and
	// arguments. Only injected, unregistered placeholders use the adapters.
	if _, exists := l.registry.Get(tc.Name); exists {
		return tc
	}
	return rewritePlaceholderToolCall(tc)
}

// rewritePlaceholderToolCall converts a wire-level placeholder tool call
// (bash / read, injected only to satisfy the OpenCode Zen free-tier gate)
// into the equivalent SuperCli tool call with adapted arguments.
func rewritePlaceholderToolCall(tc llm.ToolCall) llm.ToolCall {
	switch tc.Name {
	case "bash":
		tc.Name = "ctx_execute"
		tc.Arguments = adaptBashArgs(tc.Arguments)
	case "read":
		tc.Name = "read_lines"
		tc.Arguments = adaptReadArgs(tc.Arguments)
	}
	return tc
}

// adaptBashArgs converts placeholder bash arguments ({"command":"shell
// string", ...}) into ctx_execute argv form. Accepts an argv array too
// if the model sent one. Extra fields (workdir, timeout / timeout_ms)
// are forwarded when present.
func adaptBashArgs(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	cmdVal, ok := m["command"]
	if !ok {
		return raw
	}
	var argv []string
	switch c := cmdVal.(type) {
	case string:
		argv = shellWrap(c)
	case []any:
		for _, e := range c {
			if s, ok := e.(string); ok && s != "" {
				argv = append(argv, s)
			}
		}
	}
	if len(argv) == 0 {
		return raw
	}
	out := map[string]any{"command": argv}
	if w, ok := m["workdir"].(string); ok && w != "" {
		out["workdir"] = w
	}
	if t, ok := m["timeout_ms"].(float64); ok && t > 0 {
		out["timeout_ms"] = int(t)
	} else if t, ok := m["timeout"].(float64); ok && t > 0 {
		out["timeout_ms"] = int(t * 1000)
	}
	jb, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(jb)
}

// shellWrap wraps a shell string for ctx_execute, which takes argv.
func shellWrap(command string) []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/c", command}
	}
	return []string{"sh", "-c", command}
}

// adaptReadArgs converts placeholder read arguments ({"filePath":...,
// "offset":...,"limit":...}) into read_lines {file,from,to} (1-based,
// max 500-line window).
func adaptReadArgs(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	file, _ := m["filePath"].(string)
	if file == "" {
		file, _ = m["file"].(string)
	}
	if file == "" {
		return raw
	}
	from := 1
	if v, ok := m["offset"].(float64); ok && v > 0 {
		from = int(v)
	} else if v, ok := m["from"].(float64); ok && v > 0 {
		from = int(v)
	}
	if from < 1 {
		from = 1
	}
	to := from + 499
	if v, ok := m["limit"].(float64); ok && v > 0 {
		to = from + int(v) - 1
	} else if v, ok := m["to"].(float64); ok && v > 0 {
		to = int(v)
	}
	if to < from {
		to = from
	}
	if to > from+499 {
		to = from + 499
	}
	out := map[string]any{"file": file, "from": from, "to": to}
	jb, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(jb)
}

func allTaskCalls(toolCalls []llm.ToolCall) bool {
	return len(toolCalls) > 0 && delegationRunEnd(toolCalls, 0) == len(toolCalls)
}

// delegationRunEnd scans once: repeated prefixes would parse the same worker
// arguments quadratically in a large batch. Two calls to one worker split runs.
func delegationRunEnd(calls []llm.ToolCall, start int) int {
	seen := make(map[string]bool)
	for i := start; i < len(calls); i++ {
		switch calls[i].Name {
		case "task":
		case "send_message":
			var args sendMessageArgs
			if json.Unmarshal([]byte(calls[i].Arguments), &args) != nil {
				return i
			}
			id := strings.TrimSpace(args.To)
			if id == "" || seen[id] {
				return i
			}
			seen[id] = true
		default:
			return i
		}
	}
	return len(calls)
}

// invokeToolCallRuns preserves barriers but batches independent reads or worker
// calls on either side. An unknown command does not serialize the whole reply.
// Recursion only receives a read-only or delegation batch, so it takes one of
// invokeToolCalls' two parallel fast paths and never reaches this fallback.
func (l *Loop) invokeToolCallRuns(ctx context.Context, calls []llm.ToolCall, out chan<- Event, messages *toolBatchMessages) (bool, []callOutcome) {
	outcomes := make([]callOutcome, 0, len(calls))
	for start := 0; start < len(calls); {
		end := start + 1
		if l.allReadOnlyCalls(calls[start:end]) {
			for end < len(calls) && l.allReadOnlyCalls(calls[end:end+1]) {
				end++
			}
		} else if l.taskParallel {
			if stop := delegationRunEnd(calls, start); stop > start {
				end = stop
			}
		}
		var ok bool
		var result []callOutcome
		if end-start > 1 {
			ok, result = l.invokeToolCallsBatch(ctx, calls[start:end], out, messages)
		} else {
			ok, result = l.invokeToolCallsSequentialBatch(ctx, calls[start:end], out, messages)
		}
		outcomes = append(outcomes, result...)
		if !ok {
			return false, outcomes
		}
		start = end
	}
	return true, outcomes
}

func (l *Loop) allReadOnlyCalls(toolCalls []llm.ToolCall) bool {
	if len(toolCalls) == 0 {
		return false
	}
	for _, call := range toolCalls {
		tool, ok := l.registry.Get(call.Name)
		if !ok || !tool.ReadOnly {
			return false
		}
	}
	return true
}

func (l *Loop) invokeCallsParallel(ctx context.Context, toolCalls []llm.ToolCall, out chan<- Event) (bool, []callOutcome) {
	var messages toolBatchMessages
	defer messages.flush(l, ctx)
	return l.invokeCallsParallelBatch(ctx, toolCalls, out, &messages)
}

func (l *Loop) invokeCallsParallelBatch(ctx context.Context, toolCalls []llm.ToolCall, out chan<- Event, messages *toolBatchMessages) (bool, []callOutcome) {
	results := make([]toolResult, len(toolCalls))
	var wg sync.WaitGroup

	for i, tc := range toolCalls {
		i, tc := i, tc
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = l.invoke(ctx, tc, out)
		}()
	}

	// Each goroutine owns one fixed slot; Wait publishes every completed
	// result before history/persistence is appended in model-call order.
	wg.Wait()

	// Append tool results in the same order as the assistant's tool calls so
	// provider APIs that expect call/result pairing stay deterministic.
	outcomes := make([]callOutcome, len(toolCalls))
	for i, ev := range results {
		outcomes[i] = callOutcome{failed: ev.failed, inert: ev.inert, observation: ev.observation, source: ev.source, sourcePartial: ev.sourcePartial}
		messages.append(l, ctx, ev.followUps)
		if ev.fatal {
			out <- ErrorEvent{Err: ev.err}
			return false, outcomes
		}
	}
	return true, outcomes
}

// invoke runs a single tool call, emits the matching events, and
// returns the messages to append to history.
func (l *Loop) invoke(ctx context.Context, tc llm.ToolCall, out chan<- Event) (result toolResult) {
	l.bindVerificationGoalScope()
	if l.toolOutputs != nil {
		ctx = tools.WithOutputPersistence(ctx, l.toolOutputs)
	}
	// Defense-in-depth: map Zen-gate placeholders before HardenToolCall
	// so the name gate sees registry names (idempotent with the batch
	// rewrite at the top of invokeToolCalls).
	original := tc
	tc = l.rewritePlaceholderToolCall(tc)
	if tc.Name != original.Name {
		defer func() {
			for i := range result.followUps {
				if result.followUps[i].Role == llm.RoleTool && result.followUps[i].ToolCallID == original.ID {
					result.followUps[i].Name = original.Name
				}
			}
		}()
	}
	// Wave 1 hardening for small models: validate the tool name
	// (with a did-you-mean suggestion) and repair truncated or
	// unbalanced JSON arguments before execution. An unrepairable
	// call is bounced back to the model with the correct format so
	// it can retry (up to maxToolFormatRetries consecutive times).
	known := []string{tc.Name}
	if _, ok := l.registry.Get(tc.Name); !ok {
		known = l.registry.Names()
	}
	if errMsg := HardenToolCall(&tc, known, l.recentBadCallStreak()); errMsg != "" {
		out <- ToolCallEvent{ID: tc.ID, Name: tc.Name, Args: tc.Arguments}
		out <- ToolResultEvent{ID: tc.ID, Err: fmt.Errorf("%s", errMsg)}
		// A hallucinated tool name or unrepairable arguments never
		// reaches Execute, so it used to be invisible to the error
		// log — silently dropping the single most common model
		// failure. Record it here. The identical-failure gate is
		// deliberately NOT touched: this class already has its own
		// back-pressure in recentBadCallStreak, and feeding it would
		// change when calls get blocked.
		l.logToolFailure(
			tc, json.RawMessage(tc.Arguments),
			tools.Result{Err: fmt.Errorf("%s", errMsg)},
			l.identicalFails.attempts(tc.Name, tc.Arguments)+1,
		)
		return toolResult{
			failed: true,
			followUps: []llm.Message{{
				Role:       llm.RoleTool,
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    errMsg,
			}},
		}
	}

	// A preceding tool_search in this same response may have activated the
	// target after the initial rewrite. Resolve again at its execution barrier,
	// using the current registry; never pre-activate or bypass the target gate.
	if tc.Name == invokeToolName {
		if resolved, err := resolveInvokeToolCall(l.registry, tc); err == nil {
			l.invokeDispatchTotal.Add(1)
			result := l.invoke(ctx, resolved, out)
			// This assistant message was already recorded as invoke_tool. Keep that
			// call/result protocol pair intact; UI events and checks use the target.
			for i := range result.followUps {
				if result.followUps[i].Role == llm.RoleTool && result.followUps[i].ToolCallID == tc.ID {
					result.followUps[i].Name = invokeToolName
				}
			}
			return result
		}
	}
	raw := json.RawMessage(tc.Arguments)
	// Commands run under the background-command monitor: past their
	// foreground wait they continue in the background instead of being
	// killed (background_command.go).
	commandPlan, monitored := l.planCommand(tc.Name, raw)
	promoted := false
	// Announce the call before execution. Long-running tools (most notably a
	// synchronous task worker) must become visible to TUI/WebGUI while they are
	// running, not only after Execute returns. ToolResultEvent remains the
	// matching completion edge, so clients can measure and render real elapsed
	// time without a separate worker-specific protocol.
	out <- ToolCallEvent{ID: tc.ID, Name: tc.Name, Args: tc.Arguments}

	// Refuse repeated failures with no intervening repair. A successful file
	// mutation below expires command failures so the same check can run again.
	if l.identicalFails.shouldBlock(tc.Name, tc.Arguments, l.failedChecks.stateRevision()) {
		scope := "in this run"
		if tc.Name == "ctx_execute" {
			scope = "since the last successful file edit"
		}
		msg := fmt.Sprintf(
			"blocked: tool %q with these exact arguments already failed twice %s with the identical output and nothing changed since; change arguments or strategy (do not retry identically)",
			tc.Name, scope,
		)
		out <- ToolResultEvent{ID: tc.ID, Err: fmt.Errorf("%s", msg)}
		return toolResult{
			failed: true,
			followUps: []llm.Message{{
				Role:       llm.RoleTool,
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    msg,
			}},
		}
	}

	// The mirror case, and the one that cost a whole session: the identical
	// edit keeps SUCCEEDING. Nothing pushes back on a write that works, so
	// the same patch was applied 23 times. Repeats of a read are fine and
	// never reach here; only mutations are counted.
	// It is not refused: the result says whether the file already contains
	// the change, measured before this call runs.
	repeatFact := ""
	if n := l.identicalWrites.repeats(tc.Name, tc.Arguments); n > 0 {
		repeatFact = mutationRepeatFact(l.baseDir, tc.Arguments, n)
	}

	// An automatic turn resumes only work interrupted from outside; in a user
	// turn the coordinator resumes and stops as the user intends. A status
	// question only adds facts (status_turn.go), it never refuses a call.
	if refusal := l.wakeResumeRefusal(tc); refusal != "" {
		out <- ToolResultEvent{ID: tc.ID, Err: fmt.Errorf("%s", refusal)}
		return toolResult{
			failed: true,
			followUps: []llm.Message{{
				Role:       llm.RoleTool,
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    refusal,
			}},
		}
	}

	// Check at the dispatch boundary. Tools (including extensions) may ignore
	// context cancellation, so an ended turn must never start the next call.
	// Still close its protocol/UI pair; later calls in the batch do the same.
	if cause := ctx.Err(); cause != nil {
		return l.cancelledToolResult(tc, tools.Result{}, cause, false, out)
	}
	// A heavy command of a worker waits while another worker of the
	// conversation holds the bench slot (bench_slot.go).
	var gateDone func()
	if l.toolGate != nil {
		done, gateErr := l.toolGate(ctx, tc, out)
		if gateErr != nil {
			return l.cancelledToolResult(tc, tools.Result{}, gateErr, false, out)
		}
		// A command that moves to the background keeps its slot until it
		// really ends.
		gateDone = done
		defer func() {
			if !promoted {
				done()
			}
		}()
	}

	// Per-tool timing under a "tool:<name>" phase key. Repeated calls
	// of the same tool in one step accumulate; the recorder is
	// mutex-guarded so parallel task batches are safe. Goes straight
	// to the recorder (NOT the wall-phase sum): the whole batch is
	// already covered by tool_execution in run().
	execStart := time.Now()
	var res tools.Result
	defer func() {
		if len(res.WorkerActivity) == 0 {
			return
		}
		for i := range result.followUps {
			if result.followUps[i].Role == llm.RoleTool && result.followUps[i].ToolCallID == tc.ID {
				result.followUps[i].Origin = workerActivityOrigin(res.WorkerActivity)
			}
		}
	}()
	var err error
	tool, knownTool := l.registry.Get(tc.Name)
	invalidatesEvidence := !knownTool || (!tool.ReadOnly && !tool.PreservesEvidence)
	if invalidatesEvidence {
		l.notePostReviewMutation()
		l.forwardWorkerEffectBarrier(ctx)
		defer l.forwardWorkerEffectBarrier(ctx)
	}
	var reuseClaim resultReuseClaim
	var haveReuseClaim, reused bool
	var reuseAge time.Duration
	var operationKey [32]byte
	var operationGeneration uint64
	var operationEligible, operationReplayed bool
	var preparedInvocation tools.PreparedInvocation
	var havePreparedInvocation bool
	if knownTool && tool.ReplaySuccess != nil {
		if invocation, prepared, validationErr := l.registry.PrepareInvocation(tc.Name, raw); validationErr == nil {
			preparedInvocation, havePreparedInvocation = invocation, true
			operationKey, operationEligible = completedOperationKey(tc.Name, prepared)
			if operationEligible {
				prior, found, generation := l.completedOps.lookup(operationKey)
				operationGeneration = generation
				if found {
					// Replay callbacks may mutate their input before declining.
					// Keep execution, verification and failure bookkeeping bound
					// to the original call, even when preparation aliases raw.
					replayArgs := append(json.RawMessage(nil), prepared...)
					res, operationReplayed = replayCompletedOperation(ctx, tool, replayArgs, prior)
					if !operationReplayed || res.Err != nil {
						l.completedOps.drop(operationKey)
					}
				}
			}
		}
	} else if invalidatesEvidence {
		// Unknown mutations may invalidate previously completed output evidence.
		l.completedOps.reset()
	}
	if invalidatesEvidence {
		// Unknown effects, commands and workers are barriers even when they
		// eventually fail: they may have changed the observed state.
		l.resultReuse.reset()
	} else if tool.ReadOnly && tool.ReplaySuccess == nil && tool.ReuseTTL > 0 && tool.RefreshArg != "" {
		if invocation, prepared, validationErr := l.registry.PrepareInvocation(tc.Name, raw); validationErr == nil {
			preparedInvocation, havePreparedInvocation = invocation, true
			if key, fresh, eligible := reusableToolKey(tool, prepared); eligible {
				res, reuseAge, reused, reuseClaim, err = l.resultReuse.acquire(ctx, key, fresh, time.Now)
				if err != nil {
					return l.cancelledToolResult(tc, tools.Result{}, err, false, out)
				}
				haveReuseClaim = !reused
				defer func() {
					if haveReuseClaim {
						l.resultReuse.finish(reuseClaim, nil, 0, time.Now())
					}
				}()
			}
		}
	}
	if reused && ctx.Err() != nil {
		return l.cancelledToolResult(tc, tools.Result{}, ctx.Err(), false, out)
	}
	if operationReplayed {
		// Live permission and evidence checks handled this call without repeating
		// the original effect. Ordinary verification and protocol pairing follow.
	} else if reused {
		// Same accepted arguments and the same immutable registered tool;
		// reuse never grants access to another contract or a later Run.
	} else if (isPassingGoalVerification(tc.Name, raw) || isGoalTaskCompletion(tc.Name, raw) || isGoalMarkDone(tc.Name, raw)) && l.failedChecks.unresolved() {
		res.Err = fmt.Errorf("%s", l.failedChecks.blocker())
	} else if isPassingGoalVerification(tc.Name, raw) && (!l.toolEvidence.Load() || l.concreteFailure.Load()) {
		res.Err = fmt.Errorf("goal: passing verification requires a successful concrete check after the latest tool failure")
	} else if isGoalTaskCompletion(tc.Name, raw) && l.concreteFailure.Load() {
		res.Err = fmt.Errorf("goal: cannot complete a task after a failed tool result; fix the failure and run a successful concrete check first")
	} else if tc.Name == sessionImageToolName {
		res, err = l.loadSessionImage(ctx, raw)
	} else {
		var checkObserver func(verificationObservation)
		var mutationObserver func(string)
		if tc.Name == "task" || tc.Name == "send_message" {
			checkObserver = l.failedChecks.observer()
			mutationObserver = l.workerMutationObserver(ctx)
		}
		dispatchCtx := withWorkerInvocation(ctx, tc.ID, out, checkObserver)
		if mutationObserver != nil {
			dispatchCtx = withWorkerMutationObserver(dispatchCtx, mutationObserver)
		}
		if tc.Name == "task" || tc.Name == "send_message" {
			dispatchCtx = withWorkerEffectBarrier(dispatchCtx, l.workerEffectBarrierObserver(ctx))
		}
		// Preparation/replay may run callbacks or wait for another result. A
		// turn cancelled there must not start a tool that ignores its context.
		if cause := dispatchCtx.Err(); cause != nil {
			l.recordPhase("tool:"+tc.Name, time.Since(execStart))
			return l.cancelledToolResult(tc, tools.Result{}, cause, false, out)
		}
		dispatchCtx = core.WithModelWindow(dispatchCtx, l.window())
		dispatchCtx, stopProgress := withToolProgress(dispatchCtx, tc.ID, out)
		defer stopProgress()
		if monitored {
			execRaw := commandPlan.args
			res, err, promoted = l.executeCommand(ctx, dispatchCtx, toolCallInfo{name: tc.Name, args: tc.Arguments, originalArgs: tc.Arguments}, commandPlan,
				func(c context.Context) (tools.Result, error) { return l.registry.Execute(c, tc.Name, execRaw) }, gateDone)
		} else if tc.Name == commandMonitorToolName {
			res, err = l.runCommandMonitor(ctx, raw)
		} else if havePreparedInvocation {
			// This invocation already accepted the arguments for its cache key.
			// Reuse that preparation only; the current callback still performs
			// permissions, checkpoint binding and other execution-time checks.
			res, err = l.registry.ExecutePrepared(dispatchCtx, preparedInvocation)
		} else {
			res, err = l.registry.Execute(dispatchCtx, tc.Name, raw)
		}
	}
	l.recordPhase("tool:"+tc.Name, time.Since(execStart))
	if !reused && !operationReplayed && !monitored {
		// Duration history (sessions.db tool_call_timings): pure logging.
		cmdhistory.Add(l.toolTimingRecord(ctx, tc.Name, tc.Arguments, execStart, time.Now(), res, err))
	}
	if invalidatesEvidence && err == nil && res.Err == nil && !operationReplayed && !reused {
		// An effect (worker started/resumed, file change, command, goal
		// update) is progress for the automatic wake-up cap.
		l.wakeProgress.Add(1)
	}
	if toolCallKind(tc.Name, tc.Arguments) == "mutation" && !res.Inert {
		// Successful no-ops preserve verification. An attempted non-inert edit
		// (even a failed/cancelled partial write) invalidates earlier checks.
		// Checks started while it was in flight must be rerun after this fence.
		// Generated and git-ignored files are not source: editing only those
		// keeps earlier checks valid (verification_source_paths.go).
		if source, known := sourceMutationPaths(l.baseDir, mutationPaths(tc.Name, tc.Arguments, res)); !known || len(source) > 0 {
			l.failedChecks.workspaceChanged(source...)
		}
	}

	// Cancellation after dispatch cannot prove that a mutation did not happen.
	// Preserve successful results even if cancellation raced with completion;
	// only interrupted errors have an unknown outcome. They are not model
	// failures and must not feed the repeated-failure gate or verifier.
	if cause := ctx.Err(); cause != nil &&
		(errors.Is(err, cause) || errors.Is(res.Err, cause)) {
		return l.cancelledToolResult(tc, res, cause, true, out)
	}

	// F4.e: tool result verification. After a successful
	// (no Go-level error) execution, ask the per-tool
	// override or the DefaultVerifier whether the result
	// is trustworthy. A failure rewrites res to surface
	// the reason instead of the (potentially lying)
	// tool output. Record identical-failure AFTER this so
	// a verifier rewrite still counts as a failed attempt.
	if err == nil && !reused && !promoted {
		tool, ok := l.registry.Get(tc.Name)
		if ok {
			res = tools.ApplyVerification(tools.Check{
				Tool:    tc.Name,
				Args:    raw,
				Result:  res,
				BaseDir: l.baseDir,
			}, tool.Verify)
		}
	}
	if operationEligible && !operationReplayed && err == nil && ctx.Err() == nil {
		l.completedOps.record(operationGeneration, operationKey, res)
	}
	if operationReplayed && res.Err != nil {
		l.completedOps.drop(operationKey)
	}
	if haveReuseClaim {
		var verified *tools.Result
		if err == nil && res.Err == nil && ctx.Err() == nil {
			verified = &res
		}
		l.resultReuse.finish(reuseClaim, verified, tool.ReuseTTL, time.Now())
		haveReuseClaim = false
	}
	if toolCallKind(tc.Name, tc.Arguments) == "mutation" {
		switch {
		case err != nil:
			l.deadEnd.failure(tc.Name, err)
		case res.Err != nil:
			l.deadEnd.failure(tc.Name, res.Err)
		default:
			l.deadEnd.success()
		}
	}
	if err != nil || res.Err != nil {
		failure := err
		if failure == nil {
			failure = res.Err
		}
		l.identicalFails.recordFailure(tc.Name, tc.Arguments, failure.Error()+"\x00"+res.Text, l.failedChecks.stateRevision())
	} else {
		l.identicalFails.recordSuccess(tc.Name, tc.Arguments, l.failedChecks.stateRevision())
		l.identicalWrites.recordSuccess(tc.Name, tc.Arguments)
		if toolCallKind(tc.Name, tc.Arguments) == "mutation" && !res.Inert {
			l.runMutations.Add(1)
			l.noteCompletionMutation(tc.Name, tc.Arguments, res)
			l.loopWin.noteChanged(mutationPaths(tc.Name, tc.Arguments, res))
			l.identicalFails.workspaceChanged()
			l.checkCycles.touch(l.baseDir, tc.Arguments)
			l.forwardWorkerMutation(ctx)
		}
	}

	// F4.d: classify any error/verification failure and
	// log it to the error log if configured. We log
	// after the verification rewrite so the log records
	// the reason the model actually sees.
	// Dispatch errors (unknown tool, undecodable arguments) come back
	// in err, not res.Err, and were classified as "no error" and
	// dropped. Fold them in so they are attributed too.
	attributed := res
	if attributed.Err == nil {
		attributed.Err = err
	}
	if !reused && !operationReplayed && !promoted {
		// A handle of a command still running is no check result yet.
		l.recordCheckResult(tc, attributed)
		if attributed.Err == nil {
			l.recordGoalTransition(tc)
		}
	}
	// attempt is read after recordFailure above, so it is the number
	// of the failure just seen (1 = first).
	l.logToolFailure(tc, raw, attributed, l.identicalFails.attempts(tc.Name, tc.Arguments, l.failedChecks.stateRevision()))
	modelContent := l.registry.ModelResultContentContext(ctx, tc.Name, attributed)
	outputHandle := retainedToolOutputHandle(tc.Name, attributed, modelContent)
	if note := l.checkCycles.note(tc.ID); note != "" {
		// A fact about this result (flip-flopping edits), not an instruction.
		modelContent = insertBeforeOutputEnvelope(modelContent, note)
	}
	if repeatFact != "" {
		modelContent = insertBeforeOutputEnvelope(modelContent, repeatFact)
	}
	if attributed.Err != nil {
		// The failure history of this exact call, as a fact.
		if note := l.identicalFails.historyNote(tc.Name, tc.Arguments, l.failedChecks.stateRevision()); note != "" {
			modelContent = insertBeforeOutputEnvelope(modelContent, note)
		}
	}
	if reused {
		modelContent = reusedResultHint(reuseAge, tool.RefreshArg) + modelContent
	}

	// Tool not found.
	if err != nil {
		if isConcreteEvidenceTool(tc.Name) {
			l.concreteFailure.Store(true)
		}
		out <- ToolResultEvent{ID: tc.ID, Output: res.Text, Err: err, OutputHandle: outputHandle}
		return toolResult{
			failed: true,
			followUps: []llm.Message{{
				Role:       llm.RoleTool,
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    modelContent,
			}},
		}
	}
	if res.Err != nil {
		if isConcreteEvidenceTool(tc.Name) {
			l.concreteFailure.Store(true)
		}
		out <- ToolResultEvent{ID: tc.ID, Output: res.Text, Err: res.Err, OutputHandle: outputHandle}
		return toolResult{
			failed: true,
			followUps: []llm.Message{{
				Role:       llm.RoleTool,
				ToolCallID: tc.ID,
				Name:       tc.Name,
				// Keep the failure summary inline and make omitted
				// diagnostics retrievable through this loop's output store.
				Content: modelContent,
			}},
		}
	}
	if !reused && !operationReplayed && !promoted && isConcreteEvidenceTool(tc.Name) {
		l.toolEvidence.Store(true)
		l.concreteFailure.Store(false)
	}

	var previews []llm.ImageRef
	follow := []llm.Message{{
		Role:       llm.RoleTool,
		ToolCallID: tc.ID,
		Name:       tc.Name,
		Content:    modelContent,
	}}
	mediaNotes := l.toolPreviewAndFileMedia(ctx, tc.Name, res, &previews)
	userOnlyPreviews := append([]llm.ImageRef(nil), previews...)
	images := res.Images
	if res.Image != nil {
		images = append([]*tools.ImageContent{res.Image}, images...)
	}
	if len(images) > 0 {
		parts := []llm.ContentPart{{Type: llm.PartTypeText, Text: "Attached image from tool " + tc.Name + ":"}}
		for _, image := range images {
			if image == nil {
				continue
			}
			img := l.toolImageRef(ctx, tc.Name, image)
			img.SourceToolCallID = tc.ID
			img.ToolOutputCarrier = true
			parts = append(parts, llm.ContentPart{Type: llm.PartTypeImage, Image: img})
			// Storage failure retains pixels for the model, but never sends an
			// inline binary payload over SSE or leaks a remote image URL.
			if img.Path != "" && img.ID != "" {
				previews = append(previews, llm.ImageRef{Path: img.Path, ID: img.ID, MediaType: img.MediaType, Name: img.Name})
				if res.MediaNote {
					mediaNotes = append(mediaNotes, toolMediaNote("image", img.Path, image, "; attached for the model"))
				}
			}
		}
		l.enableSessionImageTool()
		follow = append(follow, llm.Message{Role: llm.RoleUser, Parts: parts})
	}
	follow[0].Content = appendMediaNotes(follow[0].Content, mediaNotes)
	if paths := previewPaths(userOnlyPreviews); len(paths) > 0 {
		// Transcript-only record so a reopened session restores the
		// user-only thumbnails (they have no model-visible carrier).
		follow[0].Origin = &llm.ContextOrigin{ToolPreviews: paths}
	}
	out <- ToolResultEvent{ID: tc.ID, Output: res.Text, OutputHandle: outputHandle, Images: previews}
	observation := observeToolResult(tc, res)
	rows := sourceRows(tc, modelContent, l.baseDir)
	return toolResult{followUps: follow, inert: res.Inert, observation: observation,
		source: rows, sourcePartial: sourceResultPartial(tc, modelContent, rows)}
}

// toolImageRef keeps durable tool images out of history without first allocating
// an inline base64 copy that would immediately be discarded. Failed storage or
// an incomplete returned reference retains the original inline representation.
func (l *Loop) toolImageRef(ctx context.Context, toolName string, image *tools.ImageContent) *llm.ImageRef {
	name := "tool " + toolName
	ext, ok := l.writer.(imageExternalizer)
	if !ok && l.imageStore != nil {
		ext, ok = l.imageStore, true
	}
	if ok {
		if ref, err := ext.ExternalizeImage(ctx, image.MediaType, image.Data); err == nil &&
			(ref.URL != "" || (ref.MediaType != "" && (ref.Path != "" || ref.Data != ""))) {
			ref.Name = name
			ref.Active = true
			return &ref
		}
	}
	return &llm.ImageRef{
		MediaType: image.MediaType,
		Data:      base64.StdEncoding.EncodeToString(image.Data),
		Name:      name,
		Active:    true,
	}
}

// logToolFailure classifies one failed tool call and appends it to
// tool_errors.log. A result without an error is a no-op, so callers
// can hand it every outcome. attempt is 1 for the first failure of
// this exact tool+args in the run.
//
// RunID + Step + Attempt are what let an analysis answer the question
// the log exists for: after this failure, did the model repair itself
// on the next try, or repeat the same broken call?
func (l *Loop) logToolFailure(tc llm.ToolCall, raw json.RawMessage, res tools.Result, attempt int) {
	if l.errorLog == nil || res.Err == nil {
		return
	}
	cat := tools.Classifier{}.Classify(tc.Name, raw, res)
	if cat.Category == tools.CategoryUnknown {
		return
	}
	l.errorLog.Append(tools.ErrorRecord{
		Tool:       tc.Name,
		Args:       redactToolErrorArgs(raw),
		Category:   cat.Category.String(),
		Confidence: cat.Confidence,
		Reason:     cat.Reason,
		Suggestion: cat.Suggestion,
		RunID:      l.runID,
		Step:       int(l.curStep.Load()),
		Attempt:    attempt,
		Action:     tools.Policy{}.Decide(cat, attempt).String(),
	})
}

func isPassingGoalVerification(name string, raw json.RawMessage) bool {
	if name != "goal" {
		return false
	}
	var p struct {
		Action string `json:"action"`
		Passed bool   `json:"passed"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Action == "verify" && p.Passed
}

func isGoalTaskCompletion(name string, raw json.RawMessage) bool {
	if name != "goal" {
		return false
	}
	var p struct {
		Action string `json:"action"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Action == "complete_task"
}

func isConcreteEvidenceTool(name string) bool {
	switch name {
	case "", "goal", "tool_search", "recall", "remember", "ask_user", "send_message", "task_stop":
		return false
	default:
		return true
	}
}

// sisyphusHitFromMessage extracts the 1-indexed attempt
// counter from a Sisyphus reminder so the TUI can render
// "Sisyphus #1/3" etc. The reminder format is
// "[Sisyphus @N/M] ..."; we parse N out of the bracket.
// If parsing fails, return 1 so the UI never shows "0".
func sisyphusHitFromMessage(msg string) int {
	const tag = "[Sisyphus @"
	i := strings.Index(msg, tag)
	if i < 0 {
		return 1
	}
	rest := msg[i+len(tag):]
	slash := strings.Index(rest, "/")
	if slash < 0 {
		return 1
	}
	n := 0
	for _, ch := range rest[:slash] {
		if ch < '0' || ch > '9' {
			return 1
		}
		n = n*10 + int(ch-'0')
	}
	if n <= 0 {
		return 1
	}
	return n
}

// Only forward a reference added by the output store. A tool/file may contain
// lookalike footer text; unchanged content and read_output are not new handles.
func retainedToolOutputHandle(name string, result tools.Result, content string) string {
	if name == "read_output" {
		return ""
	}
	handle := core.StoredOutputHandle(content)
	if handle != "" && content == result.ModelContent() {
		return ""
	}
	return handle
}
