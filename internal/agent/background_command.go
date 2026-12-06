package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"supercli/internal/system/bgcmd"
	"supercli/internal/system/cmdhistory"
	"supercli/internal/tools"
	"supercli/internal/tools/ctxexec"
)

// Long commands are never lost (2026-12). The measured week: 235 commands of
// workers hit their timeout (typically 900 s) and were killed; their output
// was thrown away and most were started again, ~12% of all worker time.
//
// Every ctx_execute now runs under a background-command monitor
// (internal/system/bgcmd). Its timeout_ms (or command_timeout_ms) is the
// foreground wait, not a kill: a command still running then moves to the
// background with its output going to a file, the call returns a handle, and
// the completion (exit code, duration vs the usual time, output tail and the
// full-output file) arrives later as a notification. A worker whose answer
// would end while its commands run waits for that notification without any
// model call (backgroundRun.wait); an alert or a requested check-in wakes it
// earlier. The coordinator (orchestrator mode or with workers running) keeps
// its shorter foreground wait so worker reports are never blocked.
//
// Code stops a command only at the safety ceiling (bg_command_max_hours,
// announced before) or when the worker run that owns it ends.

const (
	coordinatorForegroundMS = 120_000
)

// coordinatorForeground is the coordinator's foreground wait (tests).
var coordinatorForeground = time.Duration(coordinatorForegroundMS) * time.Millisecond

// SetConversationWorkers lets the host report the conversation's running
// workers, including those started by earlier runs (their loops are not this
// one). Before, only this loop's own workers counted, so a long command in a
// new run blocked for 25 minutes while 11 reports of earlier workers waited.
func (l *Loop) SetConversationWorkers(count func() int) {
	l.wakeMu.Lock()
	l.conversationWorkers = count
	l.wakeMu.Unlock()
}

// ConversationActiveWorkers is the conversation's running background work:
// the host's conversation-wide count, at least this loop's own.
func (l *Loop) ConversationActiveWorkers() int {
	n := int(l.backgroundActive.Load())
	l.wakeMu.Lock()
	count := l.conversationWorkers
	l.wakeMu.Unlock()
	if count != nil {
		if all := count(); all > n {
			n = all
		}
	}
	return n
}

// commandPlan is how one ctx_execute runs: its foreground wait and the
// runner's backstop limit.
type commandPlan struct {
	args       json.RawMessage
	foreground time.Duration
	backstop   time.Duration // the runner's own limit (beyond the ceiling)
}

// planCommand reports whether a call runs under the background-command
// monitor, with its foreground wait: the call's timeout_ms, else the
// configured default; for a coordinator with workers at most
// coordinatorForeground.
func (l *Loop) planCommand(name string, raw json.RawMessage) (commandPlan, bool) {
	if name != "ctx_execute" {
		return commandPlan{}, false
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return commandPlan{}, false
	}
	cfg := bgcmd.CurrentConfig()
	var timeout int64
	if v, ok := args["timeout_ms"]; ok {
		_ = json.Unmarshal(v, &timeout)
	}
	foreground := cfg.ForegroundDefault
	if timeout > 0 {
		foreground = time.Duration(timeout) * time.Millisecond
	}
	if l.route == RouteCoordinator && (l.orchestrator || l.ConversationActiveWorkers() > 0) {
		foreground = min(foreground, coordinatorForeground)
	}
	foreground = min(foreground, cfg.Ceiling)
	// The arguments stay as the model wrote them; the runner's own limit
	// becomes a backstop beyond the ceiling through the context
	// (ctxexec.WithTimeoutOverride), so the monitor, not the timeout_ms,
	// decides when a command is stopped (only at the announced ceiling).
	return commandPlan{args: raw, foreground: foreground, backstop: cfg.Ceiling + time.Minute}, true
}

type commandOutcome struct {
	res tools.Result
	err error
}

// executeCommand runs a planned command. It returns its result when it ends
// within the foreground wait; otherwise the command moves to the background
// and the result is a handle (promoted = true). releaseGate (the bench slot)
// is released when the command really ends.
func (l *Loop) executeCommand(ctx, dispatchCtx context.Context, tc toolCallInfo, plan commandPlan,
	exec func(context.Context) (tools.Result, error), releaseGate func()) (res tools.Result, err error, promoted bool) {
	owner := ""
	if w, ok := ctx.Value(workerSelfKey{}).(*Worker); ok && w != nil {
		owner = w.ID
	}
	display := commandText(tc.args)
	cmd := bgcmd.Begin(bgcmd.Spec{Owner: owner, Conversation: l.SessionID(), Tool: tc.name,
		Pattern: cmdhistory.ToolPattern(tc.name, json.RawMessage(tc.originalArgs)), Display: display})
	runCtx, cancel := context.WithCancel(context.WithoutCancel(dispatchCtx))
	runCtx = ctxexec.WithLiveObserver(runCtx, cmd.Observer())
	runCtx = ctxexec.WithTimeoutOverride(runCtx, plan.backstop)
	started := time.Now()
	done := make(chan commandOutcome, 1)
	go func() {
		r, e := exec(runCtx)
		done <- commandOutcome{r, e}
	}()
	finish := func(o commandOutcome, background bool) {
		cmd.Finish(exitText(o.res, o.err, cmd.KillReason()))
		rec := l.toolTimingRecord(ctx, tc.name, tc.originalArgs, started, time.Now(), o.res, o.err)
		if rec.Status == cmdhistory.StatusCanceled && !background {
			// the caller stopped it: keep canceled
		} else if reason := cmd.KillReason(); reason != "" {
			rec.Status = cmdhistory.StatusKilled
		}
		rec.MaxQuiet, rec.Background = cmd.MaxQuiet(), background
		cmdhistory.Add(rec)
	}
	timer := time.NewTimer(plan.foreground)
	defer timer.Stop()
	// The watchdog covers the foreground too: as soon as its thresholds (the
	// command's own history, else the settings) find the run unusual, the
	// command moves to the background instead of holding the call until
	// timeout_ms (30 min by default).
	unusual := cmd.WatchForeground()
	var early *bgcmd.Event
	select {
	case o := <-done:
		cancel()
		finish(o, false)
		return o.res, o.err, false
	case <-ctx.Done():
		cancel()
		o := <-done
		finish(o, false)
		return o.res, o.err, false
	case <-timer.C:
	case ev := <-unusual:
		early = &ev
	}

	deliver := l.backgroundDelivery(ctx)
	run := backgroundRunFrom(ctx)
	worker := inWorkerRun(ctx)
	var runDone func()
	if worker {
		// The worker's final answer waits for this command (no model call).
		runDone = run.start()
	} else {
		l.backgroundActive.Add(1)
	}
	notify := func(ev bgcmd.Event) {
		switch ev.Kind {
		case bgcmd.EventHung, bgcmd.EventBusy, bgcmd.EventSlow:
			l.alert.note(string(ev.Kind)) // evidence for an automatic stop
		}
		deliver(context.Background(), ev.Text)
		if worker {
			run.nudge()
		}
	}
	cmd.Promote(notify, cancel)
	if early != nil {
		l.alert.note(string(early.Kind)) // evidence for an automatic stop
	}
	l.enableCommandMonitorTool()
	ended := make(chan struct{})
	if worker {
		// The worker run that owns the command ended (stopped, failed, step
		// budget): say so in its history and stop the command.
		go func() {
			select {
			case <-ctx.Done():
				if !cmd.Background() {
					return
				}
				notify(bgcmd.Event{Kind: bgcmd.EventOwnerEnded, Cmd: cmd, Text: fmt.Sprintf(
					"<background-command-alert>\n<id>%s</id>\n<kind>%s</kind>\n<command>%s</command>\n<note>The worker run that started it ended, so SuperCli stops it now (after %s). Its output so far: %s</note>\n</background-command-alert>",
					cmd.ID, bgcmd.EventOwnerEnded, display, bgcmd.Dur(time.Since(started)), cmd.OutputPath())})
				cmd.Kill(bgcmd.EventOwnerEnded)
			case <-ended:
			}
		}()
	}
	go func() {
		o := <-done
		cancel()
		close(ended)
		finish(o, true)
		deliver(context.Background(), backgroundCommandReportFor(cmd, o.res, o.err, time.Since(started)))
		if releaseGate != nil {
			releaseGate()
		}
		if worker {
			runDone()
		} else {
			l.backgroundActive.Add(-1)
		}
	}()
	v := cmd.View()
	usual := "no earlier complete runs of this command are recorded"
	if v.Usual > 0 {
		usual = fmt.Sprintf("it usually takes ~%s (median of %d runs, p90 %s)", bgcmd.Dur(v.Usual), v.Runs, bgcmd.Dur(v.P90))
	}
	why := fmt.Sprintf("Still running after %s, so it continues in the background instead of being killed", bgcmd.Dur(plan.foreground))
	if early != nil {
		why = fmt.Sprintf("Moved to the background after %s, before its foreground wait of %s ended, because the watchdog found the run unusual (alert below); it was not stopped",
			bgcmd.Dur(time.Since(started)), bgcmd.Dur(plan.foreground))
	}
	text := fmt.Sprintf("<background-command>\n<id>%s</id>\n<status>running</status>\n<command>%s</command>\n<runtime>%s</runtime>\n<output-file>%s</output-file>\n"+
		"<note>%s; %s. "+
		"You will be notified when it ends (exit code, duration, output tail). Continue other work, or end your response to wait for the notification. "+
		"Do not start it again while it runs. Optional: command_monitor action=watch (a check-in after N minutes or when the output matches a pattern), status, output or kill.</note>\n</background-command>",
		cmd.ID, display, bgcmd.Dur(time.Since(started)), cmd.OutputPath(), why, usual)
	if early != nil {
		text += "\n" + early.Text
	}
	return tools.Result{Text: text}, nil, true
}

// toolCallInfo names the call a command belongs to (argument text before
// planning rewrote timeout_ms, for the history pattern).
type toolCallInfo struct {
	name, args, originalArgs string
}

func exitText(res tools.Result, err error, killed bgcmd.EventKind) string {
	switch {
	case killed == bgcmd.EventCeilingStop:
		return "stopped at the safety ceiling"
	case killed == bgcmd.EventOwnerEnded:
		return "stopped: worker run ended"
	case killed != "":
		return "stopped on request"
	}
	if res.Execution != nil {
		return fmt.Sprintf("exit %d", res.Execution.ExitCode)
	}
	if err != nil || res.Err != nil {
		return "failed"
	}
	return "exit 0"
}

// backgroundCommandReportFor is the completion notification of a monitored
// command: the classic report plus usual time, kill reason and output file.
func backgroundCommandReportFor(cmd *bgcmd.Command, res tools.Result, err error, took time.Duration) string {
	report := backgroundCommandReport(cmd.ID, cmd.Spec.Display, res, err, took)
	v := cmd.View()
	var extra []string
	if v.Usual > 0 {
		extra = append(extra, fmt.Sprintf("<usual>~%s (median of %d runs)</usual>", bgcmd.Dur(v.Usual), v.Runs))
	}
	switch cmd.KillReason() {
	case bgcmd.EventCeilingStop:
		extra = append(extra, "<stopped>by the safety ceiling (bg_command_max_hours)</stopped>")
	case bgcmd.EventOwnerEnded:
		extra = append(extra, "<stopped>the worker run that owned it ended</stopped>")
	case "":
	default:
		extra = append(extra, "<stopped>on request (command_monitor kill)</stopped>")
	}
	if p := cmd.OutputPath(); p != "" {
		extra = append(extra, "<output-file>"+p+"</output-file>")
	}
	if len(extra) == 0 {
		return report
	}
	return strings.Replace(report, "\n</background-command-notification>", "\n"+strings.Join(extra, "\n")+"\n</background-command-notification>", 1)
}

// backgroundCommandReport is the completion notification of a background
// command: exit status, duration and the end of its output.
func backgroundCommandReport(handle, command string, res tools.Result, err error, took time.Duration) string {
	status, exit := "completed", "0"
	if err == nil {
		err = res.Err
	}
	if err != nil {
		status = "failed"
		exit = "nonzero"
		var parsed struct {
			ExitCode *int `json:"exit_code"`
		}
		if json.Unmarshal([]byte(res.Text), &parsed) == nil && parsed.ExitCode != nil {
			exit = fmt.Sprint(*parsed.ExitCode)
		}
	}
	if err != nil && (errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timed out")) {
		status = "timeout"
	}
	// The output tail stays on failure and timeout: it is what says why
	// (the error text alone replaced it before).
	output := strings.TrimSpace(res.Text)
	if len(output) > 4000 {
		cut := len(output) - 4000
		for cut < len(output) && !utf8.RuneStart(output[cut]) {
			cut++
		}
		output = "..." + output[cut:]
	}
	if err != nil && !strings.Contains(output, err.Error()) {
		if output != "" {
			output += "\n"
		}
		output += "error: " + err.Error()
	}
	return fmt.Sprintf("<background-command-notification>\n<id>%s</id>\n<status>%s</status>\n<exit-code>%s</exit-code>\n<duration>%s</duration>\n<command>%s</command>\n<output>%s</output>\n</background-command-notification>",
		handle, status, exit, took.Round(time.Second), command, strings.TrimSpace(output))
}

// commandText is a command's argv joined for notices.
func commandText(args string) string {
	var a struct {
		Command []string `json:"command"`
	}
	if json.Unmarshal([]byte(args), &a) != nil || len(a.Command) == 0 {
		return "command"
	}
	text := strings.Join(a.Command, " ")
	if len(text) > 300 {
		text = text[:300] + "..."
	}
	return strings.NewReplacer("<", "(", ">", ")").Replace(text)
}

// backgroundCommandCard is one background command on a worker card: static
// facts only; the card's clock computes the runtime (no update stream).
type backgroundCommandCard struct {
	ID        string `json:"id"`
	Pattern   string `json:"pattern"`
	Command   string `json:"command"`
	StartedMS int64  `json:"started_ms"`
	UsualMS   int64  `json:"usual_ms,omitempty"`
	Runs      int    `json:"runs,omitempty"`
}

// watchWorkerCommands emits a "bg_commands" progress event whenever the
// worker's set of background commands changes (event-driven, no polling).
func watchWorkerCommands(owner string, emit func(WorkerProgressEvent)) func() {
	stop := make(chan struct{})
	go func() {
		last := "[]"
		for {
			changed := bgcmd.Changes()
			views := []backgroundCommandCard{}
			for _, c := range bgcmd.OwnedBackground(owner) {
				v := c.View()
				views = append(views, backgroundCommandCard{ID: v.ID, Pattern: v.Pattern, Command: v.Display, StartedMS: v.StartedMS, UsualMS: v.UsualMS, Runs: v.Runs})
			}
			data, _ := json.Marshal(views)
			if string(data) != last {
				last = string(data)
				select {
				case <-stop:
					return
				default:
				}
				emit(WorkerProgressEvent{Kind: "bg_commands", Output: last})
			}
			select {
			case <-stop:
				return
			case <-changed:
			}
		}
	}()
	return sync.OnceFunc(func() { close(stop) })
}
