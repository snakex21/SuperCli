package agent

import (
	"context"
	"fmt"
	"log"
	"strings"

	"supercli/internal/llm"
)

// Compaction inside the running turn. Automatic compaction normally
// summarizes only completed older turns, so the model never resumes from a
// summary of its own half-finished turn. Without a fixed step cap a single
// worker turn can grow past the context window on its own, though; pruning
// old tool results slows that but does not stop it (assistant messages and
// tool arguments stay). Once the next request no longer fits under the hard
// threshold after the usual prune and compaction, the oldest steps of the
// running turn are summarized: the task message and the last
// runningTurnKeepSteps steps stay byte-for-byte, the steps between them are
// replaced by one summary message. It never runs while the request fits.

// runningTurnKeepSteps is how many of the newest steps stay verbatim.
const runningTurnKeepSteps = 6

const runningTurnSummaryHeader = "[Earlier steps of this same turn, summarized automatically so the turn fits the context window. " +
	"The task above is unchanged; continue it from the newest steps below and do not redo finished work. " +
	"Full details stay in the session history (search_history).]\n\n"

func (l *Loop) maybeCompactRunningTurn(ctx context.Context, out chan<- Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	window := l.windowResolution()
	hard := autoCompactThreshold(window.Tokens)
	estimate := l.nextRequestTokenEstimate()
	// The larger of the calibrated and the local estimate: the request is
	// refused when either exceeds the window (completeOnce).
	if hard <= 0 || max(estimate.Effective, estimate.Raw) <= hard {
		return nil
	}
	from, cut, ok := runningTurnCompactRange(l.Messages)
	if !ok {
		return nil
	}
	keep := leadingSystemCount(l.Messages)
	prefix := make([]llm.Message, 0, keep+1+cut-from)
	prefix = append(prefix, l.Messages[:keep]...)
	prefix = append(prefix, l.Messages[from-1])
	prefix = append(prefix, l.Messages[from:cut]...)
	summary := ""
	if l.summarizer != nil {
		var err error
		summary, err = l.summarizePrefix(ctx, prefix)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			log.Printf("agent: running-turn summary failed, using the step digest: %v", err)
		}
	}
	if strings.TrimSpace(summary) == "" {
		// No summary model (or it failed): a factual digest of the omitted
		// steps instead of ending the run on an overflow.
		summary = runningTurnDigest(l.Messages[from:cut], l.loopWin.changedFiles())
	}
	if !compactionReduces(append(l.Messages[:keep:keep], l.Messages[from:cut]...), summary) {
		return nil
	}
	removed := l.replaceMessageRange(from, cut, llm.Message{Role: llm.RoleUser, Content: runningTurnSummaryHeader + strings.TrimSpace(summary)})
	if out != nil && removed > 0 {
		ev := AutoCompactEvent{
			Note: l.lastCompactNote, Removed: removed, Window: window.Tokens,
			Estimated: estimate.Effective, RawEstimated: estimate.Raw, EstimateSource: estimate.Source,
			ExactBase: estimate.ExactBase, Threshold: hard, ThresholdSource: window.Source,
			WindowSource: window.Source, Reason: "running-turn",
		}
		select {
		case out <- ev:
		case <-ctx.Done():
		}
	}
	return nil
}

// runningTurnCompactRange returns [from, cut): the steps of the running turn
// after its task message and before the newest runningTurnKeepSteps steps.
// cut is always the start of a step (an assistant message), so every kept
// tool result keeps its call.
func runningTurnCompactRange(all []llm.Message) (from, cut int, ok bool) {
	keep := leadingSystemCount(all)
	user := -1
	for i := len(all) - 1; i >= keep; i-- {
		if isConversationUserTurn(all[i]) {
			user = i
			break
		}
	}
	if user < 0 {
		return 0, 0, false
	}
	var starts []int
	for i := user + 1; i < len(all); i++ {
		if all[i].Role == llm.RoleAssistant {
			starts = append(starts, i)
		}
	}
	if len(starts) <= runningTurnKeepSteps+1 {
		return 0, 0, false
	}
	from, cut = user+1, starts[len(starts)-runningTurnKeepSteps]
	return from, cut, cut-from >= 2
}

// replaceMessageRange replaces l.Messages[from:to) with msg, keeping the
// hidden flags of every surviving message. Returns the messages removed.
func (l *Loop) replaceMessageRange(from, to int, msg llm.Message) int {
	if from < 0 || to > len(l.Messages) || to-from < 1 {
		return 0
	}
	oldHidden := l.hidden
	messages := make([]llm.Message, 0, len(l.Messages)-(to-from)+1)
	messages = append(messages, l.Messages[:from]...)
	messages = append(messages, msg)
	messages = append(messages, l.Messages[to:]...)
	l.Messages = messages
	l.resetTailPins()
	l.resetHidden()
	keepHidden := func(oldIndex, newIndex int) {
		if oldIndex < len(oldHidden) && oldHidden[oldIndex] {
			l.ensureHidden(len(l.Messages))
			l.hidden[newIndex] = true
		}
	}
	for i := 0; i < from; i++ {
		keepHidden(i, i)
	}
	for i := to; i < len(oldHidden); i++ {
		keepHidden(i, from+1+i-to)
	}
	l.chatWindowStart = 0
	l.persistProjection(context.Background())
	return to - from - 1
}

// runningTurnDigest lists the omitted steps' tool calls (oldest first, the
// middle elided when long) and the files the run changed.
func runningTurnDigest(steps []llm.Message, changed []string) string {
	var calls []string
	for _, m := range steps {
		for _, c := range m.ToolCalls {
			calls = append(calls, c.Name+" "+headRunes(strings.Join(strings.Fields(c.Arguments), " "), 100))
		}
	}
	const shown = 40
	var b strings.Builder
	fmt.Fprintf(&b, "%d earlier tool calls of this turn are omitted (their results were already used). Oldest first:\n", len(calls))
	for i, c := range calls {
		if len(calls) > shown && i == shown/2 {
			fmt.Fprintf(&b, "  … %d more …\n", len(calls)-shown)
		}
		if len(calls) > shown && i >= shown/2 && i < len(calls)-shown/2 {
			continue
		}
		fmt.Fprintf(&b, "  - %s\n", c)
	}
	if len(changed) > 0 {
		fmt.Fprintf(&b, "Files changed in this run so far: %s\n", strings.Join(changed, ", "))
	}
	return b.String()
}
