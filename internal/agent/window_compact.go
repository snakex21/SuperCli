package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"supercli/internal/llm"
)

// serverTruncatedReason compacts after the server silently cut a prompt (as
// context-limit), but a summary that cannot shrink the history while the
// request still fits the hard window keeps the history instead of failing
// the turn: the only evidence was a reported input count.
const serverTruncatedReason = "server-truncated"

func (l *Loop) maybeAutoCompact(ctx context.Context, out chan<- Event, reason string) error {
	if err := l.maybeAutoCompactHistory(ctx, out, reason); err != nil {
		return err
	}
	// One very long turn (a worker with no step cap) cannot be helped by
	// compacting older turns: compact the oldest steps of the running turn
	// itself once it no longer fits (running_turn_compact.go).
	return l.maybeCompactRunningTurn(ctx, out)
}

func (l *Loop) maybeAutoCompactHistory(ctx context.Context, out chan<- Event, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	window := l.windowResolution()
	w := window.Tokens
	hardThreshold := autoCompactThreshold(w)
	threshold, thresholdSource := l.effectiveCompactThreshold(hardThreshold, window.Source)
	if reason != "" {
		// A provider context-limit retry was triggered by the hard window, not
		// by the learned performance budget.
		threshold, thresholdSource = hardThreshold, window.Source
	}
	estimate := l.nextRequestTokenEstimate()
	est := estimate.Effective
	// Below the hard safety boundary, background work must not hold up the
	// next request. Consume ready summaries in the speculative band as well
	// as above a learned latency budget, rather than waiting for overflow.
	backgroundOnly := reason == "" && est <= hardThreshold && l.speculativeCompactEnabled()
	startBackground := backgroundOnly && float64(est) >= speculativeCompactFrac*float64(threshold)
	if reason == "" && est <= threshold {
		if !startBackground && !l.speculativeCompactReady() {
			return nil
		}
	}
	if startBackground {
		l.maybeStartSpeculativeCompact(ctx)
	}
	history := l.compactionHistory()
	all := history.messages
	var split int
	if reason == "" {
		// Speculative auto-compaction must never summarize the user turn that
		// is still running. A conservative/unknown window (the 16k fallback)
		// can otherwise compact the same long tool-heavy turn repeatedly and
		// make the agent resume from its own lossy summary. Only a real
		// provider context-limit error is allowed to use the full-history
		// "big hammer" selected by compactSplit.
		split = history.autoCompactSplit()
	} else {
		split = completedCompactSplit(history, w)
	}
	keep := leadingSystemCount(all)
	if split <= keep {
		return nil
	}
	prefix := all[:split]
	if len(prefix) <= leadingSystemCount(prefix) {
		return nil
	}
	if reason == "" && !hasFreshCompactablePrefix(prefix, len(prefix)) {
		// Fixed request overhead (system prompt/tool schemas) can itself sit
		// above the reserve boundary. Re-summarizing an existing summary cannot reduce that
		// overhead and would otherwise spend one model call every step.
		return nil
	}
	if reason == "" && l.autoCompactRejected(prefix) {
		return nil
	}
	removed := 0
	if l.summarizer != nil {
		// The summary is a model call: label it and book its wall
		// time as model:compact, so context_prepare (which wraps
		// this whole function on the pre-call path) keeps measuring
		// pure CLI overhead.
		// A summary of a still-valid shorter prefix is useful too: only
		// replace the messages it actually covered, never the grown suffix.
		summary, err, covered, ok := l.takeSpeculativeCompact(ctx, prefix, !backgroundOnly)
		if !ok {
			if backgroundOnly {
				return nil
			}
			summary, err = l.summarizePrefix(ctx, prefix)
		} else {
			split = covered
			prefix = all[:split]
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// A configured summarizer must supply usable task memory. Failing it
		// must not silently replace older requirements with a cleared marker.
		if err != nil || strings.TrimSpace(summary) == "" {
			if backgroundOnly {
				l.rejectAutoCompact(prefix)
				return nil // optional background work must not abort a fitting request
			}
			if err != nil {
				return fmt.Errorf("summarize context: %w", err)
			}
			return fmt.Errorf("summarize context: empty summary")
		}
		requestPrefix := history.requestPrefix(split)
		if !compactionReduces(requestPrefix, summary) {
			if (reason == "" || reason == serverTruncatedReason) && est <= hardThreshold {
				// Only the learned performance budget triggered this, so the
				// request still fits the hard window: a summary as large as a
				// short older prefix (observed 717 -> 730 tokens) keeps the exact
				// history and the run continues. The prefix is remembered so
				// later steps do not pay for it again. Above the hard threshold
				// or after a real context-limit error it still fails loudly.
				l.rejectAutoCompact(prefix)
				return nil
			}
			before := compactablePrefixTokens(requestPrefix)
			after := llm.EstimateMessageTokens(llm.Message{Role: llm.RoleUser, Content: summary})
			return fmt.Errorf("summarize context: insufficient reduction (%d -> %d tokens)", before, after)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		removed = l.CompactPrefixWithSummary(summary, history.originalSplit(split))
	} else {
		// Legacy loops without a summarizer keep two recent user turns.
		// A configured helper's error never enters this lossy fallback.
		if err := ctx.Err(); err != nil {
			return err
		}
		removed = l.HideLastUserTurns(2)
	}
	if removed == 0 {
		return nil
	}
	switch reason {
	case "":
		reason = "auto"
	case serverTruncatedReason:
		reason = "context-limit"
	}
	ev := AutoCompactEvent{
		Note:    l.lastCompactNote,
		Removed: removed, Window: w, Estimated: est, RawEstimated: estimate.Raw,
		EstimateSource: estimate.Source, ExactBase: estimate.ExactBase,
		Threshold: threshold, ThresholdSource: thresholdSource, WindowSource: window.Source,
		Reason: reason,
	}
	if out != nil {
		select {
		case out <- ev:
		case <-ctx.Done():
		}
	}
	return nil
}

func hasFreshCompactablePrefix(all []llm.Message, split int) bool {
	keep := leadingSystemCount(all)
	lastUser := -1
	for i := len(all) - 1; i >= keep; i-- {
		if isConversationUserTurn(all[i]) {
			lastUser = i
			break
		}
	}
	if lastUser == keep && (IsLegacyCompactionSummary(all[keep]) || strings.Contains(all[keep].Content, "continued from a previous conversation that was compacted to save context")) {
		// The summary is still the current turn's only user message. Tool
		// calls/results appended after it do not create older history yet.
		return false
	}
	if split > len(all) {
		split = len(all)
	}
	for _, msg := range all[keep:split] {
		if !IsLegacyCompactionSummary(msg) && !strings.Contains(msg.Content, "continued from a previous conversation that was compacted to save context") {
			return true
		}
	}
	return false
}

// autoCompactSplit returns the start of the second-newest user turn.
// Automatic threshold-based compaction may summarize only completed older
// turns; the active turn and its immediately preceding instruction/correction
// survive byte-for-byte. When fewer than three user turns exist, it returns the
// leading-system boundary and the caller skips speculative compaction. A real
// context-limit error still uses compactSplit for emergency recovery.
func autoCompactSplit(all []llm.Message) int {
	keep := leadingSystemCount(all)
	users := 0
	for i := len(all) - 1; i >= keep; i-- {
		if isConversationUserTurn(all[i]) {
			users++
			if users == 2 {
				return i
			}
		}
	}
	return keep
}

func leadingSystemCount(all []llm.Message) int {
	keep := 0
	for keep < len(all) && all[keep].Role == llm.RoleSystem {
		keep++
	}
	return keep
}

// CompactNow performs a user-requested, summary-backed compaction immediately.
// Unlike the emergency auto path it never falls back to silently hiding
// history: if the summary call fails, the durable model projection stays
// unchanged and the UI receives the real error.
func (l *Loop) CompactNow(ctx context.Context) (AutoCompactEvent, error) {
	window := l.windowResolution()
	w := window.Tokens
	estimate := l.nextRequestTokenEstimate()
	est := estimate.Effective
	if l.summarizer == nil {
		return AutoCompactEvent{}, fmt.Errorf("manual compaction is unavailable: no summarizer")
	}
	history := l.compactionHistory()
	all := history.messages
	split := completedCompactSplit(history, w)
	keep := 0
	for keep < len(all) && all[keep].Role == llm.RoleSystem {
		keep++
	}
	if split <= keep {
		return AutoCompactEvent{}, fmt.Errorf("nothing to compact")
	}
	prefix := all[:split]
	if len(prefix) <= leadingSystemCount(prefix) {
		return AutoCompactEvent{}, fmt.Errorf("nothing to compact")
	}
	// Repeated manual compaction of exactly the saved summary cannot add
	// task knowledge. Keep its facts verbatim instead of generating them
	// again. Any additional message (including a new tool result or assistant
	// fact) remains eligible; do not use the broader automatic-freshness rule.
	if body := prefix[leadingSystemCount(prefix):]; len(body) == 1 && IsLegacyCompactionSummary(body[0]) {
		return AutoCompactEvent{}, fmt.Errorf("nothing to compact")
	}
	summary, err, covered, ok := l.takeSpeculativeCompact(ctx, prefix, true)
	if !ok {
		summary, err = l.summarizePrefix(ctx, prefix)
	} else {
		split = covered
		prefix = all[:split]
	}
	if ctx.Err() != nil {
		return AutoCompactEvent{}, ctx.Err()
	}
	if err != nil {
		return AutoCompactEvent{}, fmt.Errorf("summarize context: %w", err)
	}
	if strings.TrimSpace(summary) == "" {
		return AutoCompactEvent{}, fmt.Errorf("summarize context: empty summary")
	}
	if !compactionReduces(history.requestPrefix(split), summary) {
		before := compactablePrefixTokens(history.requestPrefix(split))
		after := llm.EstimateMessageTokens(llm.Message{Role: llm.RoleUser, Content: summary})
		return AutoCompactEvent{}, fmt.Errorf("summarize context: insufficient reduction (%d -> %d tokens)", before, after)
	}
	removed := l.CompactPrefixWithSummary(summary, history.originalSplit(split))
	if removed == 0 {
		return AutoCompactEvent{}, fmt.Errorf("nothing to compact")
	}
	return AutoCompactEvent{
		Note:    l.lastCompactNote,
		Removed: removed, Window: w, Estimated: est, RawEstimated: estimate.Raw,
		EstimateSource: estimate.Source, ExactBase: estimate.ExactBase,
		Threshold: autoCompactThreshold(w), ThresholdSource: window.Source, WindowSource: window.Source,
		Reason: "manual",
	}, nil
}

// completedCompactSplit retains the active user turn even when compactSplit's
// emergency fallback selects the whole history. If the active turn alone cannot
// fit, the pre-send guard reports it rather than replacing the user's task.
func completedCompactSplit(history compactionHistory, window int) int {
	split := history.compactSplit(window)
	for i := len(history.messages) - 1; i >= leadingSystemCount(history.messages); i-- {
		if isConversationUserTurn(history.messages[i]) {
			return min(split, i)
		}
	}
	return leadingSystemCount(history.messages)
}

// Leading system messages survive compaction; counting them as savings could
// accept a summary larger than the conversation it actually replaces.
func compactablePrefixTokens(prefix []llm.Message) int {
	return llm.EstimateTokens(prefix[leadingSystemCount(prefix):])
}

func compactionReduces(prefix []llm.Message, summary string) bool {
	before := compactablePrefixTokens(prefix)
	if before <= 0 {
		return false
	}
	after := llm.EstimateMessageTokens(llm.Message{Role: llm.RoleUser, Content: summary})
	return float64(after) <= float64(before)*maxCompactionRatio
}

// compactSplit picks the summarization cut for compaction: the start of the
// second-newest user turn, so two recent turns survive verbatim
// (a small model resumes far better from its own recent messages than
// from a summary of them). Falls back to the full length — the old
// replace-everything behaviour — only when the visible recent tail
// itself eats more than half the window. Two short visible turns stay
// protected even when hidden turns were removed from the archive view.
// A manual compaction of two turns may still be worthwhile when the history
// exceeds even the largest standard summary. Compute this fixed estimate once.
var compactSmallHistoryTokens = llm.EstimateMessageTokens(llm.Message{
	Role:    llm.RoleUser,
	Content: WrapCompactSummary(strings.Repeat("x", compactLegacySummaryChars+compactFactsMaxBytes)),
})

func compactSplit(all []llm.Message, window int) int {
	keep := leadingSystemCount(all)
	split := -1
	users := 0
	for i := len(all) - 1; i >= keep; i-- {
		if isConversationUserTurn(all[i]) {
			users++
			if users == 2 {
				split = i
				break
			}
		}
	}
	if split <= keep {
		// Two short visible turns are the protected tail, not an older prefix
		// merely because hidden user messages existed in the archive. Relax
		// that protection when the visible history needs space or is already
		// larger than the capped summary, so useful manual compaction remains.
		if llm.EstimateTokens(all[keep:]) <= min(window/2, compactSmallHistoryTokens) {
			return keep
		}
		for i := len(all) - 1; i >= keep; i-- {
			if isConversationUserTurn(all[i]) {
				split = i
				break
			}
		}
		if split <= keep {
			return len(all) // one genuinely oversized visible turn
		}
	}
	if llm.EstimateTokens(all[split:]) > window/2 {
		return len(all)
	}
	return split
}

// contextLimitPhrases are matched (lowercased) against provider
// errors to detect a context-length overflow.
var contextLimitPhrases = []string{
	"maximum context length",
	"context_length_exceeded",
	"too many tokens",
	"context length",
	"prompt is too long",
	"input is too long",
	"exceeds the context window",
}

// isContextLimitErr reports whether err looks like a provider
// context-window overflow.
func isContextLimitErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, p := range contextLimitPhrases {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// contextLimitRe extracts the advertised limit from messages
// like "This model's maximum context length is 8192 tokens" or
// "context length of only 4096 tokens".
var contextLimitRe = regexp.MustCompile(`(?i)context length (?:is |of (?:only )?)?(\d+)`)

// extractContextLimit pulls the numeric context limit out of a
// provider error message. Returns 0 when absent.
func extractContextLimit(msg string) int {
	if m := promptTooLongRe.FindStringSubmatch(msg); m != nil {
		n, err := strconv.Atoi(m[2])
		if err != nil || n <= 0 {
			return 0
		}
		return n
	}
	m := contextLimitRe.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// handleContextOverflow reacts to a context-length error from
// the provider: persist the learned limit (if the message
// carries a number), compact, and tell the caller to retry
// once. Returns false when err is not a context-limit error.
//
// minLearnedContextLimit guards the persisted value. The learned
// file has no expiry and is shared by every front-end, so one
// gateway hiccup that happens to phrase an unrelated 4xx as
// "context length of only N tokens" would otherwise pin every
// future session to a nonsense window forever. Real limits below
// this floor exist only on self-hosted runtimes, and those report
// through provider metadata, not through error strings.
const minLearnedContextLimit = 4096

func (l *Loop) handleContextOverflow(ctx context.Context, err error, out chan<- Event) (bool, error) {
	// Preserve explicit context-limit repair for a rejection with no model
	// progress, even if delivered as an error-only stream. Once any progress
	// occurred, keep the partial reply instead of compacting and replaying it.
	var accepted *acceptedStreamError
	if (errors.As(err, &accepted) && accepted.hadProgress) || !isContextLimitErr(err) {
		return false, nil
	}
	if lim := extractContextLimit(err.Error()); lim >= minLearnedContextLimit && l.learnLimit != nil {
		l.learnLimit(l.modelID, lim)
	}
	// The provider measured the rejected request exactly: calibrate the next
	// estimates with it, so a session the estimator undercounts compacts in
	// time from now on.
	if real, _, _ := parsePromptTooLong(err); real > 0 {
		raw := l.estimateNextRequestTokensRaw()
		recordEstimateRatio(l.modelID, real, raw)
		l.sessUsageMu.Lock()
		l.contextBaseExact, l.contextBaseEstimated, l.contextBaseRoute = real, raw, l.route
		l.sessUsageMu.Unlock()
	}
	if compactErr := l.maybeAutoCompact(ctx, out, "context-limit"); compactErr != nil {
		return false, compactErr
	}
	return true, nil
}

// summarizePrefix measures helper inference separately from local context work.
func (l *Loop) summarizePrefix(ctx context.Context, prefix []llm.Message) (string, error) {
	l.stopSpeculativeCompact() // never two summaries at once
	start := time.Now()
	var scope compactToolScope
	if l.registry != nil {
		scope.activeTools = l.registry.ActiveNames
	}
	ctx = withCompactWindow(context.WithValue(ctx, compactToolScopeKey{}, scope), l.windowResolution().Tokens)
	ctx = withCompactNotice(ctx, func(text string) { l.Emit(NoticeEvent{Text: text}) })
	var note string
	ctx = context.WithValue(ctx, compactNoteSinkKey{}, &note)
	summary, err := l.summarizer(llm.WithPurpose(ctx, llm.PurposeCompact), l.provider, prefix)
	l.lastCompactNote = note
	l.recordAuxWall(llm.PurposeCompact, time.Since(start))
	return summary, err
}
