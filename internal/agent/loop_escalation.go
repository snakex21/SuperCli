package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Loop escalation. A worker the loop detectors suspect of looping is not
// stopped on its own: a detector can be wrong about a worker that is making
// real progress. It is paused with its whole context kept, and its report
// to the coordinator carries the evidence - what repeated, its last actions,
// the files it changed recently and its progress/state file. That report
// starts an automatic turn, and the coordinator decides: resume it with
// guidance, resume it as is (a false positive), stop it, or report to the
// user and reassign the task. An automatic turn may resume a loop-paused
// worker at most loop_escalation_resumes times (default 2) without real
// progress: the count belongs to the worker's progress mark (file changes
// and distinct successful results over its whole life), so a worker that
// changed files or found new evidence since its last pause starts a fresh
// count (interrupted_resume.go). After that the coordinator reports to the
// user.

// maxLoopResumes is the cap on automatic-turn resumes after suspected loops
// with no progress in between (setting loop_escalation_resumes).
func maxLoopResumes() int { return limitValue("loop_escalation_resumes") }

// loopPausePrefix starts the saved reason of a loop-paused worker (the GUI
// shows it as "paused - possible loop, the coordinator checks").
const loopPausePrefix = "loop suspected — paused for the coordinator: "

// loopActionsShown is how many of the last actions the evidence lists.
const loopActionsShown = 12

var progressFileRe = regexp.MustCompile(`(?i)^(state|progress|todo|notes?|plan|status)(\.[a-z0-9_-]+)?\.(md|txt)$`)

// loopEscalationReport is the report of a loop-paused worker: its last
// text plus the evidence the coordinator decides on.
func loopEscalationReport(w *Worker, text string, le *LoopError) string {
	var b strings.Builder
	if t := strings.TrimSpace(text); t != "" {
		b.WriteString(t)
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "[%s paused: suspected loop — not stopped, its context is kept. The coordinator decides.]\n", w.ID)
	fmt.Fprintf(&b, "What repeated: %s\n", strings.TrimPrefix(le.Error(), "agent: "))
	var actions, changed []string
	if w.Loop != nil {
		actions = w.Loop.loopWin.recent(loopActionsShown)
		changed = w.Loop.loopWin.changedFiles()
	}
	if len(actions) > 0 {
		fmt.Fprintf(&b, "Last %d actions:\n", len(actions))
		for i, a := range actions {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, a)
		}
	}
	if len(changed) == 0 {
		b.WriteString("Files changed recently: none in this run.\n")
	} else {
		fmt.Fprintf(&b, "Files changed recently (newest last): %s\n", strings.Join(changed, ", "))
	}
	if name, head := workerProgressFile(w, changed); name != "" {
		fmt.Fprintf(&b, "Progress file %s (start):\n%s\n", name, head)
	} else {
		b.WriteString("Progress file: none found.\n")
	}
	fmt.Fprintf(&b, "Decide: resume it with send_message to %s and concrete guidance (\"you are repeating X; try Y / check Z\"), "+
		"resume it as is if this was a false positive, stop it with task_stop, or report to the user and reassign or split the task. "+
		"An automatic turn may resume it after a suspected loop at most %d times without real progress (file changes or new evidence) in between; then report to the user.", w.ID, maxLoopResumes())
	return b.String()
}

// workerProgressFile finds the worker's progress/state file: one it changed
// whose name looks like one, else STATE.md / PROGRESS.md in its folder.
func workerProgressFile(w *Worker, changed []string) (string, string) {
	base := w.baseDir
	if base == "" && w.Loop != nil {
		base = w.Loop.baseDir
	}
	var candidates []string
	for i := len(changed) - 1; i >= 0; i-- {
		if progressFileRe.MatchString(filepath.Base(changed[i])) {
			candidates = append(candidates, changed[i])
		}
	}
	candidates = append(candidates, "STATE.md", "PROGRESS.md")
	for _, c := range candidates {
		path := c
		if !filepath.IsAbs(path) {
			if base == "" {
				continue
			}
			path = filepath.Join(base, path)
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			continue
		}
		const maxHead = 2000
		head := string(data)
		if len(head) > maxHead {
			head = strings.ToValidUTF8(head[:maxHead], "") + "\n…"
		}
		return c, strings.TrimRight(head, "\n")
	}
	return "", ""
}
