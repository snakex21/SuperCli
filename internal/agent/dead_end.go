package agent

import (
	"errors"
	"io/fs"
	"regexp"
	"strings"
	"sync"

	"supercli/internal/checkpoint"
	"supercli/internal/tools/core"
	"supercli/internal/tools/sandbox"
)

// deadEndLimit is how many failures of file-changing tools with the same
// kind of error, in one worker run, are reported. Only a refusal by the
// environment (a typed permission, sandbox, approval or sealed-checkpoint
// error) is a dead end that ends the worker with one clear report:
// retrying with other arguments only burns steps (Worker 312 spent 300 steps
// on 214 refused writes). Any other repeated failure (a patch that does not
// apply, a compile error) is not a dead end: the worker is paused and the
// coordinator decides on the evidence (loop_escalation.go), with its tools
// and context kept.
const deadEndLimit = 5

// deadEndStopText is the worker's stop reason (the GUI translates it).
const deadEndStopText = "SuperCli stopped this worker: %d file changes in a row failed with the same error, so retrying would not help."

// deadEndTracker counts failed file changes by error class. Reads and other
// non-changing tools in between do not reset it; a successful file change or
// a different error does.
type deadEndTracker struct {
	mu     sync.Mutex
	class  string
	sample string
	tool   string
	count  int
	// refused: every failure of the run was a typed refusal by the
	// environment (permissions, sandbox, approval, sealed checkpoint).
	refused bool
}

// environmentRefusal reports a typed error of the environment refusing the
// change (decided by error identity, never by message text).
func environmentRefusal(err error) bool {
	return err != nil && (errors.Is(err, fs.ErrPermission) || errors.Is(err, sandbox.ErrDenied) || errors.Is(err, sandbox.ErrEscape) ||
		errors.Is(err, core.ErrApprovalRequired) || errors.Is(err, checkpoint.ErrTurnSealed))
}

var (
	deadEndQuoted = regexp.MustCompile(`"[^"]*"|'[^']*'|` + "`[^`]*`")
	deadEndPath   = regexp.MustCompile(`\S*[/\\]\S*`)
	deadEndNumber = regexp.MustCompile(`\d+`)
	deadEndSpace  = regexp.MustCompile(`\s+`)
)

// deadEndClass reduces an error to its kind: names, paths and numbers that
// differ between attempts are dropped.
func deadEndClass(text string) string {
	s := strings.ToLower(strings.TrimSpace(text))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = deadEndQuoted.ReplaceAllString(s, "_")
	s = deadEndPath.ReplaceAllString(s, "_")
	s = deadEndNumber.ReplaceAllString(s, "#")
	s = deadEndSpace.ReplaceAllString(s, " ")
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}

func (d *deadEndTracker) failure(tool string, err error) {
	if err == nil {
		return
	}
	errText := err.Error()
	class := deadEndClass(errText)
	if class == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if class != d.class {
		d.class, d.count, d.refused = class, 0, true
	}
	d.refused = d.refused && environmentRefusal(err)
	d.count++
	d.sample, d.tool = strings.TrimSpace(errText), tool
}

func (d *deadEndTracker) success() {
	d.mu.Lock()
	d.class, d.sample, d.tool, d.count = "", "", "", 0
	d.mu.Unlock()
}

// due reports, once, deadEndLimit same-class failures: the count, the
// last tool and its error, and whether they were all refusals by the
// environment (a real dead end) or ordinary failures (escalated).
func (d *deadEndTracker) due() (count int, tool, sample string, refused, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.count < deadEndLimit {
		return 0, "", "", false, false
	}
	count, tool, sample, refused = d.count, d.tool, d.sample, d.refused
	d.class, d.sample, d.tool, d.count, d.refused = "", "", "", 0, false
	return count, tool, sample, refused, true
}
