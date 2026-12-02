package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"supercli/internal/llm"
)

// adaptiveReflectionProgress is reset for every Run. It deliberately uses
// only facts the CLI already has; deciding whether the answer is "good" is
// left to the reflector only after a concrete signal justifies that model
// call. Hashing the batch keeps large write_file arguments out of loop state.
type adaptiveReflectionProgress struct {
	lastBatch         [sha256.Size]byte
	haveBatch         bool
	repeatedBatches   int
	failedBatchStreak int
}

// repeatWarnCooldown is how many further calls must pass after a loop warning
// before another one is injected, so a model that is genuinely re-reading a
// file does not get a wall of identical warnings.
const repeatWarnCooldown = 4

// repeatHardLimit is the last-resort budget guard for an identical completed
// operation with comparable text or an inert result, or identical failures.
// Ordinary successful writes and failure retries have their own separate gates.
const repeatHardLimit = 50

// unchangedRoundLimit applies only when every completed operation in each
// consecutive round returned successful evidence already seen in this Run.
// New or changed evidence, failures and possible side effects reset the count.
const unchangedRoundLimit = 8

// cycleHistorySize is how many recent call fingerprints we keep to detect
// short A-B-A-B loops, not only consecutive identical calls.
const cycleHistorySize = 8

// repeatSignal is what repeatProgress.observe returns to the step loop.
type repeatSignal int

const (
	repeatNone  repeatSignal = iota
	repeatWarn               // real loop detected: inject an error, keep working
	repeatAbort              // absurd identical repetition: stop the run
)

// repeatProgress detects repeated completed operations and short cycles.
// Fresh evidence is progress even if the read arguments have not changed;
// discovering different files or pages does not count as repetition.
type repeatProgress struct {
	unchanged   unchangedProgress
	source      sourceProgress
	sourceEpoch uint64
	// Count incomplete responses, not calls, independently of compacted history
	// or changing arguments. A complete response resets this per-Run bound.
	truncatedToolResponses int
	// identicalStreak counts consecutive calls with the same fingerprint.
	identicalStreak int
	last            [sha256.Size]byte
	haveLast        bool
	// Failures have their own budget guard; they are never successful evidence.
	identicalFailureStreak int
	lastFailure            [sha256.Size]byte
	haveFailure            bool
	// recent holds completed-call fingerprints, including observed read results.
	recent [][sha256.Size]byte
	// cooldown counts down calls after a warning was issued.
	cooldown int
}

// observe combines short-cycle detection with per-operation output evidence.
// Failures are handled by the separate failure gate, not counted as successes.
func (p *repeatProgress) observe(calls []llm.ToolCall, outcomes []callOutcome) repeatSignal {
	if len(calls) == 0 {
		return repeatNone
	}
	p.unchanged.observe(calls, outcomes)
	p.source.observe(calls, outcomes)
	for i, c := range calls {
		if p.cooldown > 0 {
			p.cooldown--
		}
		o := outcomeAt(outcomes, i)
		ob := o.observation
		if i < len(outcomes) && o.failed {
			fp := toolCallFingerprint(c.Name, c.Arguments)
			if p.haveFailure && fp == p.lastFailure {
				p.identicalFailureStreak++
			} else {
				p.identicalFailureStreak = 1
			}
			p.lastFailure, p.haveFailure = fp, true
		} else {
			p.identicalFailureStreak, p.haveFailure = 0, false
		}
		if i >= len(outcomes) || o.failed || (!ob.valid && !ob.comparable && !o.inert) {
			// An edit, unknown side effect, failed read or unfinished call makes
			// a following recheck legitimate. An unobserved read may have new
			// image or other evidence; arguments cannot establish repetition.
			// Unrelated successful reads retain their per-key history when
			// only a known read failed.
			p.identicalStreak, p.haveLast, p.recent = 0, false, nil
			continue
		}
		var fp [sha256.Size]byte
		if ob.valid || ob.comparable {
			var evidence [2 * sha256.Size]byte
			copy(evidence[:sha256.Size], ob.key[:])
			copy(evidence[sha256.Size:], ob.result[:])
			fp = sha256.Sum256(evidence[:])
		} else {
			fp = toolCallFingerprint(c.Name, c.Arguments)
		}
		if p.haveLast && fp == p.last {
			p.identicalStreak++
		} else {
			p.identicalStreak = 1
		}
		p.last = fp
		p.haveLast = true
		p.recent = append(p.recent, fp)
		if len(p.recent) > cycleHistorySize {
			p.recent = p.recent[len(p.recent)-cycleHistorySize:]
		}
	}
	if p.source.unchanged >= unchangedRoundLimit || p.unchanged.rounds >= unchangedRoundLimit || p.identicalStreak >= repeatHardLimit || p.identicalFailureStreak >= repeatHardLimit {
		return repeatAbort
	}
	if p.cooldown == 0 && (p.source.warn || p.hasShortCycle() || p.unchanged.repeats >= 3 || p.unchanged.rounds >= 2) {
		p.cooldown = repeatWarnCooldown
		return repeatWarn
	}
	return repeatNone
}

func (p *repeatProgress) repeatAbortText() string {
	if p.source.unchanged >= unchangedRoundLimit {
		return fmt.Sprintf("agent: stopped — the last %d source-reading rounds only revisited unchanged lines despite different queries/ranges. The work so far is kept in this conversation", p.source.unchanged)
	}
	if p.unchanged.rounds >= unchangedRoundLimit {
		return fmt.Sprintf("agent: stopped — the last %d consecutive tool rounds returned only previously observed successful results, with no new evidence or completed change. The work so far is kept in this conversation", p.unchanged.rounds)
	}
	if p.identicalFailureStreak >= repeatHardLimit {
		return fmt.Sprintf("agent: stopped — the same tool call failed %d consecutive times without a successful intervening operation. The work so far is kept in this conversation", p.identicalFailureStreak)
	}
	return fmt.Sprintf("agent: stopped — the same completed tool call returned identical evidence or an inert result %d consecutive times. The work so far is kept in this conversation", p.identicalStreak)
}

// hasShortCycle detects short loops in recent fingerprints:
// period-1 (A A A), period-2 (A B A B), period-3 (A B C A B C).
// Observed reads include their actual results; tool_call_id is never included.
func (p *repeatProgress) hasShortCycle() bool {
	n := len(p.recent)
	if n < 3 {
		return false
	}
	// period-1: last three identical
	if p.recent[n-1] == p.recent[n-2] && p.recent[n-2] == p.recent[n-3] {
		return true
	}
	// period-2 needs 4; period-3 needs 6
	for period := 2; period <= 3; period++ {
		need := period * 2
		if n < need {
			continue
		}
		base := n - need
		ok := true
		// First half must not be all the same (would be period-1).
		allSame := true
		for i := 1; i < period; i++ {
			if p.recent[base+i] != p.recent[base] {
				allSame = false
				break
			}
		}
		if allSame {
			continue
		}
		for i := 0; i < period; i++ {
			if p.recent[base+i] != p.recent[base+period+i] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// toolKind classifies a tool for progress accounting.
// Unknown tools default to "other" and NEVER count as soft-limit progress
// and NEVER reset the discovery streak (only successful mutation/execution do).
func toolKind(name string) string {
	switch name {
	case "tool_search", "search_code", "list_dir", "read_lines", "read_many",
		"read_context", "read_image", "read_output", "read_pdf", "read_docx",
		"read_xlsx", "read_zip", "web_lookup", "web_search", "web_fetch",
		"invoke_tool", "recall", "code_intel", "process_session", "apply_skill",
		"scratchpad", "mcp_bridge", "search_history":
		return "discovery"
	case "patch_file", "create_file", "write_file", "edit_files", "make_dir", "move", "copy", "trash",
		"edit_docx", "edit_xlsx", "web_download":
		return "mutation"
	case "ctx_execute":
		return "execution"
	default:
		return "other"
	}
}

// toolCallKind resolves tools whose action can either inspect or change files.
func toolCallKind(name, args string) string {
	if name != "read_zip" {
		return toolKind(name)
	}
	var a struct {
		Action string `json:"action"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return "other"
	}
	switch a.Action {
	case "extract":
		return "mutation"
	case "", "list", "read":
		return "discovery"
	default:
		return "other"
	}
}

// callOutcome is the per-call verdict of a finished tool batch.
//
// inert means the call succeeded without producing anything new — today a
// patch that only duplicated text the file already contained. Such a call is a
// write, not progress; counting it as progress is what kept a self-repeating
// edit loop funded.
type callOutcome struct {
	failed        bool
	inert         bool
	observation   toolObservation
	source        []sourceRow // generated source rows actually exposed to the model
	sourcePartial bool        // omitted or unclassified source prevents a semantic hard stop
}

// outcomeAt is index-safe: a batch cut short by a fatal call leaves the tail
// unobserved, which reads as "neither failed nor inert" — but those calls never
// ran, so they also never match a mutation/execution name that matters.
func outcomeAt(outcomes []callOutcome, i int) callOutcome {
	if i >= 0 && i < len(outcomes) {
		return outcomes[i]
	}
	return callOutcome{}
}

// countFailures is the batch-wide failure tally the reflection heuristics and
// the user-facing notices still speak in.
func countFailures(outcomes []callOutcome) int {
	n := 0
	for _, o := range outcomes {
		if o.failed {
			n++
		}
	}
	return n
}

// identicalFailureGate keeps the failure history of identical tool calls
// (same name+normalized-args) within a Run and gives it to the model as a
// fact. It refuses a third call only when it is certain to repeat itself:
// the last two failures returned the identical output, nothing changed in
// between (no file change; command failures expire after one) and less than
// identicalFailureQuiet passed since the last one (time-dependent state: a
// flaky test, a server not up yet). Failures with different output are
// never refused.
type identicalFailureGate struct {
	mu      sync.Mutex
	counts  map[failedCallKey]int
	history map[failedCallKey]*failedCallHistory
}

// identicalFailureQuiet: after this long without the call, the state it
// depends on may have changed (time), so a retry is never refused.
const identicalFailureQuiet = time.Minute

// failureNow is the gate's clock (tests).
var failureNow = time.Now

type failedCallHistory struct {
	last     [sha256.Size]byte // hash of the last failure's output
	sameRuns int               // consecutive failures with that output
	at       time.Time         // last failure
}

type failedCallKey struct {
	fingerprint [sha256.Size]byte
	execution   bool
	state       uint64
}

func (g *identicalFailureGate) key(name, args string, state ...uint64) failedCallKey {
	key := failedCallKey{fingerprint: toolCallFingerprint(name, args), execution: name == "ctx_execute"}
	if name == "goal" {
		var p struct {
			Action, GoalID string
			TaskSeq        int `json:"task_seq"`
			Passed         bool
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(args), &fields) == nil {
			_ = json.Unmarshal(fields["action"], &p.Action)
			_ = json.Unmarshal(fields["goal_id"], &p.GoalID)
			_ = json.Unmarshal(fields["task_seq"], &p.TaskSeq)
			_ = json.Unmarshal(fields["passed"], &p.Passed)
		}
		if p.Action == "complete_task" || p.Action == "verify" || p.Action == "mark_done" {
			// Evidence prose does not change a state transition. Only an actual
			// new executor/goal state permits retrying a previously blocked action.
			if !strings.HasPrefix(p.GoalID, "g-") {
				p.GoalID = ""
			}
			if p.Action != "verify" {
				p.Passed = false
			}
			if p.Action != "complete_task" {
				p.TaskSeq = 0
			}
			canonical, _ := json.Marshal(p)
			key.fingerprint = toolCallFingerprint(name, string(canonical))
			if len(state) != 0 {
				key.state = state[0]
			}
		}
	}
	return key
}

func (g *identicalFailureGate) shouldBlock(name, args string, state ...uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		return false
	}
	k := g.key(name, args, state...)
	if g.counts[k] < 2 {
		return false
	}
	h := g.history[k]
	return h != nil && h.sameRuns >= 2 && failureNow().Sub(h.at) < identicalFailureQuiet
}

func (g *identicalFailureGate) recordFailure(name, args, output string, state ...uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		g.counts = make(map[failedCallKey]int)
	}
	if g.history == nil {
		g.history = make(map[failedCallKey]*failedCallHistory)
	}
	k := g.key(name, args, state...)
	g.counts[k]++
	sum := sha256.Sum256([]byte(output))
	h := g.history[k]
	if h == nil {
		h = &failedCallHistory{}
		g.history[k] = h
	}
	if h.sameRuns > 0 && h.last == sum {
		h.sameRuns++
	} else {
		h.last, h.sameRuns = sum, 1
	}
	h.at = failureNow()
}

// historyNote is the failure history of the call as a fact for the model
// ("" before a second failure).
func (g *identicalFailureGate) historyNote(name, args string, state ...uint64) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := g.key(name, args, state...)
	n := g.counts[k]
	h := g.history[k]
	if n < 2 || h == nil {
		return ""
	}
	same := "the last two outputs differ"
	if h.sameRuns >= 2 {
		same = fmt.Sprintf("the last %d outputs were identical", h.sameRuns)
	}
	return fmt.Sprintf("[failure history] This exact call has failed %d times in this run; %s.", n, same)
}

// attempts returns how many consecutive failures this exact call has
// accumulated in the current Run (0 = none recorded yet). Read after
// recordFailure it is the attempt number of the failure just seen.
func (g *identicalFailureGate) attempts(name, args string, state ...uint64) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		return 0
	}
	return g.counts[g.key(name, args, state...)]
}

func (g *identicalFailureGate) recordSuccess(name, args string, state ...uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		return
	}
	k := g.key(name, args, state...)
	delete(g.counts, k)
	delete(g.history, k)
}

// workspaceChanged expires only command failures. It does not turn an edit
// into a passing check, nor forgive malformed calls or repeated writes.
func (g *identicalFailureGate) workspaceChanged() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key := range g.counts {
		if key.execution {
			delete(g.counts, key)
			delete(g.history, key)
		}
	}
	// A file change may change any outcome: identical outputs before it no
	// longer prove the next call repeats itself.
	for _, h := range g.history {
		h.sameRuns = 0
	}
}

// repeatedMutationLimit is how many identical successful mutations one Run may
// apply before each further one carries the repeat fact: how often it already
// succeeded and whether the file already contains the change (set against a
// real session that sent the same successful patch_file 23 times because
// nothing told the model). The call is not refused: re-applying can be right
// (the edit was undone in between), the model decides on the fact.
const repeatedMutationLimit = 2

// identicalSuccessGate is the mirror of identicalFailureGate for calls that
// SUCCEED. Only mutations are counted: repeating a read (the same read_lines
// range after the file changed, a re-listed directory) is ordinary work, while
// re-applying the identical edit is not. Arguments are fingerprinted, so the
// gate sees through key reordering and refreshed advisory fields.
type identicalSuccessGate struct {
	mu     sync.Mutex
	counts map[[sha256.Size]byte]int
}

// repeats is how often this exact mutation already succeeded in the Run
// once that reaches repeatedMutationLimit (0 below it or for other calls).
func (g *identicalSuccessGate) repeats(name, args string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil || toolCallKind(name, args) != "mutation" {
		return 0
	}
	if n := g.counts[toolCallFingerprint(name, args)]; n >= repeatedMutationLimit {
		return n
	}
	return 0
}

// mutationRepeatFact states, before a repeated identical mutation runs,
// whether the file already contains the change: the new text of each change
// (how many times), or the exact content of a whole-file write.
func mutationRepeatFact(baseDir, args string, succeeded int) string {
	var a struct {
		Path      string  `json:"path"`
		Content   *string `json:"content"`
		New       string  `json:"new"`
		NewString string  `json:"new_string"`
		Changes   []struct {
			New string `json:"new"`
		} `json:"changes"`
	}
	fact := fmt.Sprintf("[repeat] This exact change already succeeded %d times in this run.", succeeded)
	if json.Unmarshal([]byte(args), &a) != nil || strings.TrimSpace(a.Path) == "" {
		return fact
	}
	path := a.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(baseDir, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fact + fmt.Sprintf(" %s cannot be read now (%v).", a.Path, err)
	}
	text := string(data)
	if a.Content != nil {
		if text == *a.Content {
			return fact + fmt.Sprintf(" %s already has exactly this content.", a.Path)
		}
		return fact + fmt.Sprintf(" %s does not have this content now.", a.Path)
	}
	var news []string
	for _, c := range a.Changes {
		news = append(news, c.New)
	}
	if a.New != "" {
		news = append(news, a.New)
	}
	if a.NewString != "" {
		news = append(news, a.NewString)
	}
	var parts []string
	for i, n := range news {
		if strings.TrimSpace(n) == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf("new text %d occurs %d time(s)", i+1, strings.Count(text, n)))
	}
	if len(parts) == 0 {
		return fact
	}
	return fact + fmt.Sprintf(" Before this call, in %s: %s.", a.Path, strings.Join(parts, "; "))
}

func (g *identicalSuccessGate) recordSuccess(name, args string) {
	if toolCallKind(name, args) != "mutation" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		g.counts = make(map[[sha256.Size]byte]int)
	}
	g.counts[toolCallFingerprint(name, args)]++
}

func (p *adaptiveReflectionProgress) observe(step, maxSteps int, calls []llm.ToolCall, failures int) string {
	fingerprint := toolCallBatchFingerprint(calls)
	if p.haveBatch && fingerprint == p.lastBatch {
		p.repeatedBatches++
	} else {
		p.lastBatch = fingerprint
		p.haveBatch = true
		p.repeatedBatches = 1
	}
	if failures > 0 {
		p.failedBatchStreak++
	} else {
		p.failedBatchStreak = 0
	}

	if p.failedBatchStreak >= 2 {
		return "repeated_tool_failure"
	}
	if p.repeatedBatches >= 2 {
		return "repeated_tool_batch"
	}
	if maxSteps > 1 && step == maxSteps-1 {
		return "step_budget_low"
	}
	return ""
}

func (p *adaptiveReflectionProgress) reset() {
	p.haveBatch = false
	p.repeatedBatches = 0
	p.failedBatchStreak = 0
}

// advisoryArgKeys are top-level argument fields that carry optimistic
// concurrency data rather than the identity of the requested action. The model
// refreshes them between attempts (patch_file's base_hash becomes the previous
// call's after_hash), so keeping them in the fingerprint made a byte-identical
// edit look like a brand-new call every time — measured on a real session, 19
// of 20 consecutive repeats were invisible to every repeat detector. Dropped
// only at the top level: nested user data with the same key name is content.
var advisoryArgKeys = map[string]bool{
	"base_hash": true,
}

// normalizeToolArgsJSON reorders object keys so semantically identical
// argument objects hash the same regardless of key order, and drops advisory
// fields that do not change what the call actually does.
func normalizeToolArgsJSON(args string) string {
	args = strings.TrimSpace(args)
	if args == "" || args == "null" {
		return "{}"
	}
	var v any
	decoder := json.NewDecoder(strings.NewReader(args))
	// Keep exact numbers: float64 would collapse distinct large IDs or decimals.
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
		return args
	}
	// Decode alone accepts a valid prefix; malformed/trailing input must retain
	// its own identity until normal argument validation can report the error.
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return args
	}
	if obj, ok := v.(map[string]any); ok {
		for k := range advisoryArgKeys {
			delete(obj, k)
		}
	}
	// encoding/json sorts object keys recursively. Keep objects as objects:
	// converting them to key/value arrays aliases malformed and repaired calls.
	norm, err := json.Marshal(v)
	if err != nil {
		return args
	}
	return string(norm)
}

func toolCallFingerprint(name, args string) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write([]byte(normalizeToolArgsJSON(args)))
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

func toolCallBatchFingerprint(calls []llm.ToolCall) [sha256.Size]byte {
	h := sha256.New()
	for _, call := range calls {
		fp := toolCallFingerprint(call.Name, call.Arguments)
		h.Write(fp[:])
		h.Write([]byte{0xff})
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

// messagesHaveRecentToolResult is true when the conversation tail still
// holds a tool result the model has not summarized for the user.
// Walks backward past empty assistants / system nudges.
func messagesHaveRecentToolResult(msgs []llm.Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch msgs[i].Role {
		case llm.RoleTool:
			return true
		case llm.RoleUser:
			return false
		case llm.RoleAssistant:
			if hasVisibleUserReply(msgs[i].Content) {
				return false
			}
			for _, part := range msgs[i].Parts {
				if part.Type == llm.PartTypeReasoning {
					continue
				}
				if part.Type != llm.PartTypeText || hasVisibleUserReply(part.Text) {
					return false
				}
			}
		}
	}
	return false
}

func (l *Loop) runReflection(ctx context.Context, step int, reason string, out chan<- Event) {
	if l.reflector == nil {
		return
	}
	reflStart := time.Now()
	txt, err := l.reflector.Reflect(llm.WithPurpose(ctx, llm.PurposeReflect), l.Messages)
	l.recordAuxWall(llm.PurposeReflect, time.Since(reflStart))
	if err != nil || strings.TrimSpace(txt) == "" {
		return
	}
	refMsg := llm.Message{
		Role:    llm.RoleSystem,
		Content: fmt.Sprintf("[reflection checkpoint @ step %d; reason=%s] %s", step, reason, clampReflection(txt)),
	}
	l.Messages = append(l.Messages, refMsg)
	l.persist(ctx, refMsg)
	out <- ReflectionEvent{Step: step, Text: clampReflection(txt), Reason: reason}
}

// reflectionMaxChars caps the injected reflection text so a wordy reflector
// cannot grow the conversation by hundreds of tokens per checkpoint. The
// model only needs the gist; a stable cap keeps the cost bounded. Mirrors
// ClampSummary: cuts at the last line boundary before the cap when possible.
const reflectionMaxChars = 400

func clampReflection(s string) string {
	if len(s) <= reflectionMaxChars {
		return s
	}
	cut := strings.LastIndexByte(s[:reflectionMaxChars], '\n')
	if cut < reflectionMaxChars/2 {
		cut = reflectionMaxChars
	}
	return strings.TrimSpace(s[:cut]) + "\n[reflection truncated]"
}

func (p *repeatProgress) warningText() string {
	if p.source.warn {
		return p.source.warningText()
	}
	var reason string
	if p.unchanged.repeats >= 3 {
		reason = fmt.Sprintf("[loop] %s returned the same result %d times.", p.unchanged.tool, p.unchanged.repeats)
	} else if p.unchanged.rounds >= 2 {
		reason = fmt.Sprintf("[loop] The last %d rounds returned only previously seen results.", p.unchanged.rounds)
	} else {
		reason = "[loop] Repeated tool-call cycle."
	}
	reason += " Use the collected results for the next dependent action. When all user requests are completed and verified, give the final answer; otherwise change the approach or explain the blocker."
	switch p.unchanged.tool {
	case "web_lookup", "web_search", "web_fetch":
		reason += " If the web data may have changed, request a fresh read with refresh=true."
	}
	return reason
}
