package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"supercli/internal/system/bgcmd"
	"supercli/internal/system/sysload"
	"supercli/internal/tools"
)

// command_monitor is the model's handle on background commands and on the
// machine's load. Everything it returns is a fact; the model decides what to
// do with it (wait, check in later, start heavy work now or later, stop a
// command). It never waits or polls: a check-in is a notification the code
// delivers once, when the time comes or the output matches.
const commandMonitorToolName = "command_monitor"

const commandMonitorSchema = `{
	"type":"object",
	"properties":{
		"action":{"type":"string","enum":["list","status","output","watch","kill","load"]},
		"id":{"type":"string","description":"Background command id (bgcmd-...)."},
		"lines":{"type":"integer","minimum":1,"description":"Output lines to show or to include in a check-in (default 20; output: 50)."},
		"offset":{"type":"integer","minimum":0,"description":"output: byte offset into the full output file instead of the last lines."},
		"after_minutes":{"type":"number","exclusiveMinimum":0,"description":"watch: notify after this many minutes."},
		"pattern":{"type":"string","description":"watch: notify at the first output line matching this regex (e.g. FAIL|error:)."}
	},
	"required":["action"]
}`

func commandMonitorTool() tools.Tool {
	return tools.Tool{
		Name: commandMonitorToolName,
		Description: "Background commands and machine load (facts only). list: running commands; status/output id: facts, last lines, or the full output file; " +
			"watch id: one notification after after_minutes and/or at the first output line matching pattern (no polling); kill id: stop it; " +
			"load: CPU, RAM and every running command with its CPU, memory and usual duration.",
		Schema: commandMonitorSchema,
		Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
			return tools.Result{Err: fmt.Errorf("%s: internal loop dispatcher unavailable", commandMonitorToolName)}, nil
		},
	}
}

// ensureCommandMonitorTool registers the tool (discoverable through
// tool_search) without activating it.
func (l *Loop) ensureCommandMonitorTool() {
	if l == nil || l.registry == nil {
		return
	}
	if _, ok := l.registry.Get(commandMonitorToolName); !ok {
		if err := l.registry.Register(commandMonitorTool()); err != nil {
			// Another loop sharing the registry may have registered it.
			return
		}
	}
}

// enableCommandMonitorTool activates it: a command just moved to the
// background, so the model gets the tool with no extra discovery step.
func (l *Loop) enableCommandMonitorTool() {
	if l == nil || l.registry == nil {
		return
	}
	l.ensureCommandMonitorTool()
	if _, ok := l.registry.Get(commandMonitorToolName); ok {
		l.registry.Activate(commandMonitorToolName)
	}
}

type commandMonitorArgs struct {
	Action       string  `json:"action"`
	ID           string  `json:"id"`
	Lines        int     `json:"lines"`
	Offset       *int64  `json:"offset"`
	AfterMinutes float64 `json:"after_minutes"`
	Pattern      string  `json:"pattern"`
}

func (l *Loop) runCommandMonitor(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
	var a commandMonitorArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return tools.Result{Err: fmt.Errorf("command_monitor: bad arguments: %w", err)}, nil
	}
	self := ""
	if w, ok := ctx.Value(workerSelfKey{}).(*Worker); ok && w != nil {
		self = w.ID
	}
	switch a.Action {
	case "load":
		return tools.Result{Text: bgcmd.LoadReport(false) + "\n" + autoLimitFact(AutoParallelLimit()) +
			" (in force only while max_parallel_agents is auto; a task the coordinator or a running task waits on starts over it)"}, nil
	case "list":
		return tools.Result{Text: commandList(self)}, nil
	}
	if strings.TrimSpace(a.ID) == "" {
		return tools.Result{Err: fmt.Errorf("command_monitor: %s needs id (see action=list)", a.Action)}, nil
	}
	cmd := bgcmd.Get(a.ID)
	if cmd == nil {
		return tools.Result{Err: fmt.Errorf("command_monitor: no running or recent background command %s", a.ID)}, nil
	}
	switch a.Action {
	case "status":
		return tools.Result{Text: commandStatus(cmd, max(a.Lines, 0))}, nil
	case "output":
		text, err := commandOutput(cmd, a.Lines, a.Offset)
		if err != nil {
			return tools.Result{Err: err}, nil
		}
		return tools.Result{Text: text}, nil
	case "watch":
		var re *regexp.Regexp
		if a.Pattern != "" {
			var err error
			if re, err = regexp.Compile(a.Pattern); err != nil {
				return tools.Result{Err: fmt.Errorf("command_monitor: pattern: %w", err)}, nil
			}
		}
		after := time.Duration(a.AfterMinutes * float64(time.Minute))
		id, err := cmd.AddCheckin(after, re, a.Lines)
		if err != nil {
			return tools.Result{Err: fmt.Errorf("command_monitor: %w", err)}, nil
		}
		var when []string
		if after > 0 {
			when = append(when, "in "+bgcmd.Dur(after))
		}
		if re != nil {
			when = append(when, fmt.Sprintf("at the first output line matching /%s/", re))
		}
		return tools.Result{Text: fmt.Sprintf("check-in %d set for %s: one notification %s (whichever comes first), plus the completion notification as usual. Nothing polls meanwhile.",
			id, cmd.ID, strings.Join(when, " or "))}, nil
	case "kill":
		if self != "" && cmd.Spec.Owner != self {
			return tools.Result{Err: fmt.Errorf("command_monitor: %s belongs to %s; only its owner or the coordinator stops it", cmd.ID, ownerName(cmd.Spec.Owner))}, nil
		}
		if !cmd.Kill(bgcmd.EventStopRequested) {
			return tools.Result{Err: fmt.Errorf("command_monitor: %s is not running in the background", cmd.ID)}, nil
		}
		return tools.Result{Text: fmt.Sprintf("Stopping %s; its completion notification follows with the output so far.", cmd.ID)}, nil
	}
	return tools.Result{Err: fmt.Errorf("command_monitor: unknown action %q", a.Action)}, nil
}

func ownerName(owner string) string {
	if owner == "" {
		return "the coordinator"
	}
	return owner
}

// commandList lists running commands: a worker sees its own first, the
// coordinator sees every worker's, grouped by owner (who waits on what).
func commandList(self string) string {
	cmds := bgcmd.Running()
	if len(cmds) == 0 {
		return "No commands are running."
	}
	byOwner := map[string][]bgcmd.View{}
	for _, c := range cmds {
		v := c.View()
		byOwner[v.Owner] = append(byOwner[v.Owner], v)
	}
	owners := make([]string, 0, len(byOwner))
	for o := range byOwner {
		owners = append(owners, o)
	}
	sort.Slice(owners, func(i, j int) bool {
		if (owners[i] == self) != (owners[j] == self) {
			return owners[i] == self
		}
		return owners[i] < owners[j]
	})
	var b strings.Builder
	for _, o := range owners {
		fmt.Fprintf(&b, "%s:\n", ownerName(o))
		for _, v := range byOwner[o] {
			state := "foreground"
			if v.Background {
				state = "background"
			}
			fmt.Fprintf(&b, "- %s [%s] %s · %s", v.ID, state, v.Display, bgcmd.Dur(v.Runtime))
			if v.Usual > 0 {
				fmt.Fprintf(&b, " (usual ~%s)", bgcmd.Dur(v.Usual))
			}
			if v.LastLine != "" {
				fmt.Fprintf(&b, " | last: %s", v.LastLine)
			}
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func commandStatus(cmd *bgcmd.Command, lines int) string {
	if lines == 0 {
		lines = 20
	}
	v := cmd.View()
	state := "running"
	if v.Ended {
		state = "ended (" + v.ExitText + ")"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s · %s\nowner: %s\nruntime: %s", v.ID, state, v.Display, ownerName(v.Owner), bgcmd.Dur(v.Runtime))
	if v.Usual > 0 {
		fmt.Fprintf(&b, "; usual ~%s (median of %d runs, p90 %s)", bgcmd.Dur(v.Usual), v.Runs, bgcmd.Dur(v.P90))
	}
	fmt.Fprintf(&b, "\nlast output: %s ago; %d bytes so far", bgcmd.Dur(v.Quiet), v.OutputBytes)
	if v.CPUPercent >= 0 {
		fmt.Fprintf(&b, "\nCPU (last minute): %.1f%% of one core; %d processes; %d MB", v.CPUPercent, v.Procs, v.Memory>>20)
	}
	if !v.Ended {
		fmt.Fprintf(&b, "\nmachine: %s", sysload.Read().Line())
	}
	if v.OutputPath != "" {
		fmt.Fprintf(&b, "\noutput file: %s", v.OutputPath)
	}
	fmt.Fprintf(&b, "\n--- last %d lines ---\n%s", lines, cmd.Tail(lines))
	return b.String()
}

// commandOutput reads the full output file: the last lines, or a window
// from a byte offset.
func commandOutput(cmd *bgcmd.Command, lines int, offset *int64) (string, error) {
	path := cmd.OutputPath()
	if path == "" {
		return "", fmt.Errorf("command_monitor: %s has no output file", cmd.ID)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("command_monitor: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	const window = 48 << 10
	size := info.Size()
	if offset != nil {
		start := min(max(*offset, 0), size)
		buf := make([]byte, min(window, size-start))
		n, _ := f.ReadAt(buf, start)
		return fmt.Sprintf("%s bytes %d-%d of %d:\n%s", path, start, start+int64(n), size, strings.ToValidUTF8(string(buf[:n]), "")), nil
	}
	if lines <= 0 {
		lines = 50
	}
	lines = min(lines, 400)
	start := max(size-window, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	data, _ := io.ReadAll(io.LimitReader(f, window))
	text := strings.ReplaceAll(strings.ToValidUTF8(string(data), ""), "\r\n", "\n")
	all := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return fmt.Sprintf("%s (%d bytes), last %d lines:\n%s", path, size, len(all), strings.Join(all, "\n")), nil
}

// machineLoadHint is the one-line load fact for the coordinator's automatic
// turns ("" when no command runs and no queue computed an auto limit), with
// the auto worker limit and its reasons.
func machineLoadHint() string {
	auto, autoOK := recentAutoLimit()
	if len(bgcmd.Running()) == 0 {
		if !autoOK {
			return ""
		}
		return "\n[worker queue — facts] " + autoLimitFact(auto) + "."
	}
	hint := "\n[machine load — facts, no limit is enforced on commands] " + bgcmd.LoadReport(true)
	if autoOK {
		hint += "; " + autoLimitFact(auto)
	}
	return hint + ". Details: command_monitor action=load. Starting more heavy work now or later is your call."
}
