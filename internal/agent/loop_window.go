package agent

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"supercli/internal/llm"
)

// Loop detection over a relative window (run_budget.go: there is no fixed
// step cap). The detectors of loop_reflect.go stop identical repeats and
// rounds that only return already seen evidence; this one looks at the last
// steps as a whole and stops a run only when, with no file change in the
// whole window, either
//   - at most loop_window_distinct distinct (call, arguments, result)
//     combinations were all it did, or
//   - the same error came back in at least loop_error_share_percent of the
//     window.
//
// The window is loop_window_steps long (config.LimitKnobs) and widens with
// the run: a run of N steps looks at the last max(setting, N/10) steps, so a
// long run must repeat itself for longer before it is called a loop.
//
// A call whose result changes (a build that progresses, a new file read) is
// a new combination, so polling with changing output, edit-and-test cycles
// and long explorations never trip it. It is deliberately conservative.

// loopWindowSize is the window for a run that has observed steps so far.
func loopWindowSize(observed int) int {
	n := limitValue("loop_window_steps")
	if scaled := observed / 10; scaled > n {
		n = scaled
	}
	return n
}

// LoopError stops a run that is looping; What says what repeated. Text,
// when set, is the whole message (the repeat detectors' own wording).
// A worker is not stopped on it: it is paused and the coordinator decides
// (loop_escalation.go).
type LoopError struct{ What, Text string }

func (e *LoopError) Error() string {
	if e.Text != "" {
		return e.Text
	}
	return "agent: stopped — loop: " + e.What + ". The work so far is kept in this conversation"
}

// AsLoop reports whether err stopped a run as a loop.
func AsLoop(err error) (*LoopError, bool) {
	var le *LoopError
	if errors.As(err, &le) && le != nil {
		return le, true
	}
	return nil, false
}

type loopWindowCall struct {
	name   string
	args   string
	combo  [sha256.Size]byte
	failed bool
	errKey string
	errRaw string
}

type loopWindowStep struct {
	calls    []loopWindowCall
	mutation bool
}

type loopWindow struct {
	steps         []loopWindowStep
	observed      int // steps observed in this run (sizes the window)
	lastMutations int64
	// Over the Loop's whole life (all runs of a worker, not reset per run):
	// file changes and distinct successful results. A change of either
	// since the last loop pause is real progress (loop_escalation.go).
	lifeMutations int64
	lifeEvidence  map[[sha256.Size]byte]struct{}
	// changed lists the run's most recently changed files, newest last.
	changedMu sync.Mutex
	changed   []string
}

func (w *loopWindow) reset() {
	w.steps, w.lastMutations, w.observed = nil, 0, 0
	w.changedMu.Lock()
	w.changed = nil
	w.changedMu.Unlock()
}

// noteChanged records files a successful mutation changed.
func (w *loopWindow) noteChanged(paths []string) {
	w.changedMu.Lock()
	defer w.changedMu.Unlock()
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		for i, old := range w.changed {
			if old == p {
				w.changed = append(w.changed[:i], w.changed[i+1:]...)
				break
			}
		}
		w.changed = append(w.changed, p)
	}
	if len(w.changed) > 20 {
		w.changed = w.changed[len(w.changed)-20:]
	}
}

// changedFiles returns the recently changed files, newest last.
func (w *loopWindow) changedFiles() []string {
	w.changedMu.Lock()
	defer w.changedMu.Unlock()
	return append([]string(nil), w.changed...)
}

// observe records one tool batch; results maps call id to the result text
// the model saw; mutations is the run's file-change count after the batch.
func (w *loopWindow) observe(calls []llm.ToolCall, outcomes []callOutcome, results map[string]string, mutations int64) {
	step := loopWindowStep{mutation: mutations > w.lastMutations}
	if step.mutation {
		w.lifeMutations += mutations - w.lastMutations
	}
	w.lastMutations = mutations
	for i, c := range calls {
		result := results[c.ID]
		h := sha256.New()
		h.Write([]byte(c.Name))
		h.Write([]byte{0})
		h.Write([]byte(normalizeToolArgsJSON(c.Arguments)))
		h.Write([]byte{0})
		h.Write([]byte(result))
		var combo [sha256.Size]byte
		copy(combo[:], h.Sum(nil))
		call := loopWindowCall{name: c.Name, args: headRunes(strings.Join(strings.Fields(c.Arguments), " "), 160), combo: combo, failed: outcomeAt(outcomes, i).failed}
		if call.failed {
			call.errRaw = strings.Join(strings.Fields(result), " ")
			call.errKey = strings.Map(func(r rune) rune {
				if r >= '0' && r <= '9' {
					return -1
				}
				return r
			}, call.errRaw)
		}
		step.calls = append(step.calls, call)
		if !call.failed {
			if w.lifeEvidence == nil {
				w.lifeEvidence = map[[sha256.Size]byte]struct{}{}
			}
			if len(w.lifeEvidence) < 1<<16 {
				w.lifeEvidence[combo] = struct{}{}
			}
		}
	}
	w.steps = append(w.steps, step)
	w.observed++
	if size := loopWindowSize(w.observed); len(w.steps) > size {
		w.steps = w.steps[len(w.steps)-size:]
	}
}

// progressMark summarizes the Loop's lifetime progress: file changes and
// distinct successful results. Two loop pauses with the same mark had no
// real progress between them.
func (w *loopWindow) progressMark() string {
	return fmt.Sprintf("%d/%d", w.lifeMutations, len(w.lifeEvidence))
}

// verdict returns the loop description, or "" while the run progresses.
func (w *loopWindow) verdict() string {
	size := loopWindowSize(w.observed)
	if len(w.steps) < size {
		return ""
	}
	distinct := map[[sha256.Size]byte]bool{}
	names := map[string]int{}
	errs := map[string]int{}
	sample := map[string]string{}
	for _, s := range w.steps {
		if s.mutation {
			return ""
		}
		for _, c := range s.calls {
			distinct[c.combo] = true
			names[c.name]++
			if c.failed && c.errKey != "" {
				errs[c.errKey]++
				sample[c.errKey] = c.errRaw
			}
		}
	}
	share := limitValue("loop_error_share_percent")
	for key, n := range errs {
		if n*100 >= share*size {
			return fmt.Sprintf("the same error repeated %d times in the last %d steps with no file change: %s", n, size, headRunes(sample[key], 160))
		}
	}
	if len(distinct) > 0 && len(distinct) <= limitValue("loop_window_distinct") {
		parts := make([]string, 0, len(names))
		for name, n := range names {
			parts = append(parts, fmt.Sprintf("%s ×%d", name, n))
		}
		sort.Strings(parts)
		return fmt.Sprintf("the last %d steps repeated the same %d tool call(s) with the same arguments and results and no file change (%s)",
			size, len(distinct), strings.Join(parts, ", "))
	}
	return ""
}

func headRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// toolResultTexts maps the batch's call ids to the result messages just
// appended to history.
func toolResultTexts(messages []llm.Message, calls []llm.ToolCall) map[string]string {
	want := make(map[string]bool, len(calls))
	for _, c := range calls {
		want[c.ID] = true
	}
	out := make(map[string]string, len(calls))
	for i := len(messages) - 1; i >= 0 && len(out) < len(want); i-- {
		m := messages[i]
		if m.Role == llm.RoleTool && want[m.ToolCallID] {
			if _, seen := out[m.ToolCallID]; !seen {
				out[m.ToolCallID] = m.Content
			}
		}
		if m.Role == llm.RoleAssistant && len(m.ToolCalls) > 0 && want[m.ToolCalls[0].ID] {
			break
		}
	}
	return out
}

// recent lists the last n tool calls of the window, oldest first.
func (w *loopWindow) recent(n int) []string {
	var out []string
	for i := len(w.steps) - 1; i >= 0 && len(out) < n; i-- {
		calls := w.steps[i].calls
		for j := len(calls) - 1; j >= 0 && len(out) < n; j-- {
			c := calls[j]
			line := c.name + " " + c.args
			if c.failed {
				line += "  -> error: " + headRunes(c.errRaw, 120)
			}
			out = append(out, line)
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
