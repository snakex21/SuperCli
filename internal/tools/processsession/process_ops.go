// Package processsession provides bounded, workspace-scoped long-running
// command sessions. It complements ctx_execute: short commands remain cheaper
// there, while servers, watchers and interactive programs can be started once
// and awaited on completion or inspected without restarting them.
package processsession

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"supercli/internal/system/bgcmd"
	"supercli/internal/system/childproc"
	"supercli/internal/system/sysload"
	"supercli/internal/system/processoutput"
	"supercli/internal/system/windowautomation"
	"supercli/internal/tools/core"
	"supercli/internal/tools/ctxexec"
	"supercli/internal/tools/sandbox"
)

// Zero delegates lifetime to explicit stop/manager close. Optional deadlines
// are checked before conversion so large values cannot overflow into a kill.
func sessionLifetime(timeoutMS int) (time.Duration, error) {
	if timeoutMS < 0 || int64(timeoutMS) > ctxexec.MaxTimeoutMS {
		return 0, errors.New("process_session: timeout_ms must be non-negative and fit a time.Duration")
	}
	return time.Duration(timeoutMS) * time.Millisecond, nil
}

func (m *Manager) Start(p params) (snapshot, error) {
	return m.start(context.Background(), p)
}

func (m *Manager) start(ctx context.Context, p params) (snapshot, error) {
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	if len(p.Command) == 0 {
		return snapshot{}, errors.New("process_session: command is required for start")
	}
	for i, arg := range p.Command {
		if strings.TrimSpace(arg) == "" {
			return snapshot{}, fmt.Errorf("process_session: command[%d] is empty", i)
		}
	}
	workdir := m.baseDir
	if strings.TrimSpace(p.Workdir) != "" {
		resolved, err := sandbox.ResolveSafe(m.baseDir, p.Workdir)
		if err != nil {
			return snapshot{}, fmt.Errorf("process_session: workdir: %w", err)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return snapshot{}, fmt.Errorf("process_session: workdir is not a directory: %s", p.Workdir)
		}
		workdir = resolved
	}
	env, err := validatedEnv(p.Env)
	if err != nil {
		return snapshot{}, err
	}
	lifetime, err := sessionLifetime(p.TimeoutMS)
	if err != nil {
		return snapshot{}, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return snapshot{}, errors.New("process_session: manager closed")
	}
	m.pruneLocked()
	// No fixed cap on running sessions: the count (and the machine load) is
	// a fact in the result, the model decides whether to start more.
	active := 0
	for _, item := range m.items {
		if item.running() {
			active++
		}
	}
	id := fmt.Sprintf("proc-%d", m.nextID.Add(1))
	var procCtx context.Context
	var cancel context.CancelFunc
	if lifetime == 0 {
		procCtx, cancel = context.WithCancel(context.Background())
	} else {
		procCtx, cancel = context.WithTimeout(context.Background(), lifetime)
	}
	commandKey := core.VerificationCommandKey(p.Command, workdir, env)
	effectiveEnv := append(os.Environ(), env...)
	item := &process{commandKey: &commandKey, id: id, command: append([]string(nil), p.Command...), workdir: workdir, stdout: m.newLog(id, "stdout"), stderr: m.newLog(id, "stderr"), done: make(chan struct{}), cancel: cancel, started: time.Now(), exitCode: -1, status: "running", pty: p.PTY}
	item.environment = core.CommandKey(nil, workdir, effectiveEnv)
	item.startOrder = core.NextExecutionSequence()
	if p.PTY {
		columns, rows := terminalSize(p.Columns, p.Rows)
		terminal, startErr := startPTY(p.Command, workdir, effectiveEnv, columns, rows)
		if startErr != nil {
			cancel()
			m.mu.Unlock()
			return snapshot{}, fmt.Errorf("process_session: pty start: %w", startErr)
		}
		item.stdin = terminal
		item.pid = terminal.PID()
		item.waitFn = terminal.Wait
		item.killFn = terminal.Kill
		item.resizeFn = terminal.Resize
		item.streams.Add(1)
		go func() { defer item.streams.Done(); copyText(item.stdout, terminal) }()
	} else {
		cmd := exec.CommandContext(procCtx, p.Command[0], p.Command[1:]...)
		cmd.Dir = workdir
		cmd.Env = effectiveEnv
		// Allocate caller-owned output pipes first. A StdinPipe child end is
		// owned by Cmd and is cleaned up by Start; do not create it before
		// fallible output allocations that could return without Start.
		stdout, stdoutWriter, pipeErr := os.Pipe()
		if pipeErr != nil {
			cancel()
			m.mu.Unlock()
			return snapshot{}, fmt.Errorf("process_session: stdout: %w", pipeErr)
		}
		stderr, stderrWriter, pipeErr := os.Pipe()
		if pipeErr != nil {
			cancel()
			m.mu.Unlock()
			_ = stdout.Close()
			_ = stdoutWriter.Close()
			return snapshot{}, fmt.Errorf("process_session: stderr: %w", pipeErr)
		}
		stdinReader, stdin, pipeErr := os.Pipe()
		if pipeErr != nil {
			cancel()
			m.mu.Unlock()
			_ = stdout.Close()
			_ = stdoutWriter.Close()
			_ = stderr.Close()
			_ = stderrWriter.Close()
			return snapshot{}, fmt.Errorf("process_session: stdin: %w", pipeErr)
		}
		cmd.Stdin = stdinReader
		// Own the read ends: Cmd.Wait closes StdoutPipe/StderrPipe before a
		// separately scheduled reader has necessarily drained them. Caller-
		// supplied writer files let process exit and output draining be joined.
		cmd.Stdout, cmd.Stderr = stdoutWriter, stderrWriter
		// GUI windows start minimized without activation so they never cover
		// the user's work or take focus, yet stay available for
		// screenshot/inspect_window; visible:true shows them normally.
		// Consoles stay hidden either way.
		startFn := childproc.StartMinimized
		if p.Visible {
			startFn = childproc.StartVisible
		}
		scope, startErr := startFn(cmd)
		_ = stdinReader.Close()
		if startErr != nil {
			cancel()
			m.mu.Unlock()
			_ = stdin.Close()
			_ = stdout.Close()
			_ = stdoutWriter.Close()
			_ = stderr.Close()
			_ = stderrWriter.Close()
			return snapshot{}, fmt.Errorf("process_session: start: %w", startErr)
		}
		// Only the child keeps writer handles; otherwise EOF never arrives.
		item.pid = cmd.Process.Pid
		childproc.Track(ctx, cmd) // the worker's watchdog sees its own process's CPU
		_ = stdoutWriter.Close()
		_ = stderrWriter.Close()
		item.closeOutput = func() { _ = stdout.Close(); _ = stderr.Close() }
		item.stdin = stdin
		item.waitFn = func() (int, error) {
			// Both start paths use caller-owned file streams, so the native
			// wait is complete; exec.Cmd.Wait is unavailable for the
			// minimized path, which bypasses exec's own start.
			if p.Visible {
				waitErr := cmd.Wait()
				_ = scope.Close()
				if cmd.ProcessState != nil {
					return cmd.ProcessState.ExitCode(), waitErr
				}
				return -1, waitErr
			}
			state, waitErr := cmd.Process.Wait()
			_ = scope.Close()
			if state == nil {
				return -1, waitErr
			}
			if waitErr == nil && !state.Success() {
				waitErr = &exec.ExitError{ProcessState: state}
			}
			return state.ExitCode(), waitErr
		}
		item.killFn = func() error {
			if cmd.Process == nil {
				return nil
			}
			return scope.Kill(cmd)
		}
		item.streams.Add(2)
		go func() { defer item.streams.Done(); defer stdout.Close(); copyText(item.stdout, stdout) }()
		go func() { defer item.streams.Done(); defer stderr.Close(); copyText(item.stderr, stderr) }()
	}
	item.windowBirth = windowautomation.Birth(item.pid)
	m.items[id] = item
	m.mu.Unlock()

	go item.wait(procCtx)

	yield := defaultStartYield
	if p.YieldMS != nil && *p.YieldMS >= 0 {
		yield = time.Duration(*p.YieldMS) * time.Millisecond
	}
	if yield > 1500*time.Millisecond {
		yield = 1500 * time.Millisecond
	}
	if yield > 0 {
		timer := time.NewTimer(yield)
		defer timer.Stop()
		select {
		case <-item.done:
		case <-ctx.Done():
			// Waiting and process lifetime are independent. Retain the id and
			// output so a cancelled caller can later wait or explicitly stop.
			return withLoad(item.poll(), active+1), ctx.Err()
		case <-timer.C:
		}
	}
	return withLoad(item.poll(), active+1), nil
}

// withLoad adds the facts a model needs to judge whether to start more: how
// many sessions of this workspace run (this one included) and the machine
// load. Nothing is refused by them.
func withLoad(s snapshot, active int) snapshot {
	s.ActiveSessions = active
	s.MachineLoad = sysload.Read().Line()
	return s
}

// logDir is where process logs spill once they outgrow the memory window.
func logDir() string { return filepath.Join(bgcmd.OutputDir(), "process-sessions") }

// newLog is a stream buffer whose full log spills to disk.
func (m *Manager) newLog(id, stream string) *streamBuffer {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return newSpillBuffer(maxBufferBytes, filepath.Join(logDir(), fmt.Sprintf("%s-%s-%s.log", id, hex.EncodeToString(b[:]), stream)))
}

// dropLogs removes a forgotten session's log files.
func (p *process) dropLogs() {
	if p.stdout != nil {
		p.stdout.closeSpill()
	}
	if p.stderr != nil {
		p.stderr.closeSpill()
	}
}

// A single bounded completion wait catches common immediate startup errors.
// Explicit yield_ms:0 retains the existing non-blocking launch contract.
const defaultStartYield = 500 * time.Millisecond

func copyText(dst io.Writer, src io.Reader) {
	writer := processoutput.NewWriter(dst)
	_, _ = io.Copy(writer, src)
	_ = writer.Close()
}

func (p *process) wait(procCtx context.Context) {
	type waitResult struct {
		code int
		err  error
	}
	waited := make(chan waitResult, 1)
	go func() {
		code, err := p.waitFn()
		waited <- waitResult{code: code, err: err}
	}()
	var result waitResult
	select {
	case result = <-waited:
	case <-procCtx.Done():
		_ = p.killFn()
		result = <-waited
	}
	timedOut := errors.Is(procCtx.Err(), context.DeadlineExceeded)
	// Measure native execution separately from the bounded output drain.
	p.mu.Lock()
	p.ended = time.Now()
	p.exitCode = result.code
	if result.err != nil {
		p.errText = result.err.Error()
	}
	// Publish exit only after its code/time are available to start/list.
	// Output draining can outlive the startup observation window.
	p.exited.Store(true)
	p.mu.Unlock()
	incomplete := p.drainOutput()
	p.mu.Lock()
	p.outputIncomplete = incomplete
	p.exitCode = result.code
	switch {
	case p.stopRequested:
		p.status = "stopped"
	case timedOut:
		p.status = "timeout"
	case result.err != nil:
		p.status = "failed"
		p.errText = result.err.Error()
	default:
		p.status = "done"
	}
	p.mu.Unlock()
	_ = p.stdin.Close()
	p.cancel()
	close(p.done)
}

const processOutputDrainGrace = time.Second
const processOutputWarning = "Output capture incomplete: the process exited, but inherited output pipes stayed open past the drain limit. A descendant may still be running; check its status before rerunning the command."
const processOutputPendingWarning = "Process has exited; output capture is still draining. Use wait to receive the remaining output without restarting the command."

// A descendant can inherit output handles after its parent exits. Bound the
// drain, close only our readers, then join them before publishing completion.
// PTY handles retain their existing terminal-specific lifetime behavior.
func (p *process) drainOutput() bool {
	if p.closeOutput == nil {
		p.streams.Wait()
		return false
	}
	drained := make(chan struct{})
	go func() { p.streams.Wait(); close(drained) }()
	timer := time.NewTimer(processOutputDrainGrace)
	defer timer.Stop()
	select {
	case <-drained:
		return false
	case <-timer.C:
		p.closeOutput()
		<-drained
		return true
	}
}

// Wait uses the existing completion channel, without timers or periodic reads.
// Cancelling the wait leaves the process and its unread output available to a
// later call. The process lifetime and explicit stop still control termination.
func (m *Manager) Wait(ctx context.Context, id string) (snapshot, error) {
	item, err := m.get(id)
	if err != nil {
		return snapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	select {
	case <-ctx.Done():
		return snapshot{}, ctx.Err()
	case <-item.done:
		// Return all still-retained output, not just the first poll-sized chunk:
		// that chunk can omit the final diagnostic. The agent's existing output
		// store bounds the model view and makes a larger result retrievable.
		return item.snapshot(maxBufferBytes), nil
	}
}

func (m *Manager) Poll(id string) (snapshot, error) {
	item, err := m.get(id)
	if err != nil {
		return snapshot{}, err
	}
	return item.poll(), nil
}

func (p *process) poll() snapshot {
	return p.snapshot(maxPollBytes)
}

func (p *process) snapshot(maxBytes int) snapshot {
	p.mu.Lock()
	out, nextOut, omittedOut := p.stdout.readTextFrom(p.stdoutCursor, maxBytes)
	errOut, nextErr, omittedErr := p.stderr.readTextFrom(p.stderrCursor, maxBytes)
	p.stdoutCursor, p.stderrCursor = nextOut, nextErr
	status, code, errText := p.status, p.exitCode, p.errText
	started, ended, incomplete := p.started, p.ended, p.outputIncomplete
	pattern, port, readyAt := p.readyPattern, p.readyPort, p.readyAt
	readyValid := p.readyValid
	exited := p.exited.Load()
	if p.execution == nil && (status == "done" || status == "failed") && code >= 0 {
		// Read the retained capture independently of polling cursors. Earlier
		// polls must not hide SKIP/no-tests diagnostics from verification.
		allOut, _, lostOut := p.stdout.readTextFrom(0, maxBufferBytes)
		allErr, _, lostErr := p.stderr.readTextFrom(0, maxBufferBytes)
		if p.pty {
			allOut = stripTerminalControl(allOut)
		}
		p.execution = &core.ExecutionEvidence{Command: append([]string(nil), p.command...), Workdir: p.workdir,
			Environment: p.environment, StartedAt: started, Completed: true, ExitCode: code,
			StartedSequence: p.startOrder,
			OutputComplete:  !incomplete && lostOut == 0 && lostErr == 0,
			Stdout:          string(allOut), Stderr: string(allErr)}
	}
	execution := p.execution
	p.mu.Unlock()
	duration := time.Since(started)
	if !ended.IsZero() {
		duration = ended.Sub(started)
	}
	if p.pty {
		out = stripTerminalControl(out)
	}
	s := snapshot{CommandKey: p.commandKey, ID: p.id, Status: status, Command: append([]string(nil), p.command...), Workdir: p.workdir, DurationMS: duration.Milliseconds(), Stdout: strings.ToValidUTF8(string(out), "?"), Stderr: strings.ToValidUTF8(string(errOut), "?"), OmittedOut: omittedOut, OmittedErr: omittedErr, Error: errText, PTY: p.pty}
	s.Execution = execution
	if incomplete {
		s.OutputIncomplete = true
		s.OutputWarning = processOutputWarning
	}
	if status != "running" && code >= 0 {
		s.ExitCode = &code
	}
	if status == "running" && exited {
		s.Status = "exited_draining"
		s.OutputPending, s.OutputWarning = true, processOutputPendingWarning
		if code >= 0 {
			s.ExitCode = &code
		}
	}
	if !readyAt.IsZero() {
		s.Ready = s.Status == "running" && readyValid
		s.ReadyPattern, s.ReadyPort, s.ReadyAt = pattern, port, readyAt.Format(time.RFC3339Nano)
	}
	s.describeState()
	return s
}

func (m *Manager) Write(id, input string, newline bool) (snapshot, error) {
	if len(input) > maxWriteBytes {
		return snapshot{}, fmt.Errorf("process_session: input too large (%d bytes; max %d)", len(input), maxWriteBytes)
	}
	item, err := m.get(id)
	if err != nil {
		return snapshot{}, err
	}
	item.mu.Lock()
	if item.status != "running" {
		item.mu.Unlock()
		return snapshot{}, fmt.Errorf("process_session: %s is %s", id, item.status)
	}
	stdin := item.stdin
	item.mu.Unlock()
	if newline {
		if item.pty {
			input += "\r"
		} else {
			input += "\n"
		}
	}
	if _, err := io.WriteString(stdin, input); err != nil {
		return snapshot{}, fmt.Errorf("process_session: write %s: %w", id, err)
	}
	return item.poll(), nil
}

func (m *Manager) Resize(id string, columns, rows int) (snapshot, error) {
	item, err := m.get(id)
	if err != nil {
		return snapshot{}, err
	}
	if columns < 20 || columns > 500 || rows < 5 || rows > 200 {
		return snapshot{}, errors.New("process_session: resize requires columns 20..500 and rows 5..200")
	}
	item.mu.Lock()
	if item.status != "running" {
		status := item.status
		item.mu.Unlock()
		return snapshot{}, fmt.Errorf("process_session: %s is %s", id, status)
	}
	resize := item.resizeFn
	item.mu.Unlock()
	if resize == nil {
		return snapshot{}, fmt.Errorf("process_session: %s was not started with pty=true", id)
	}
	if err := resize(columns, rows); err != nil {
		return snapshot{}, fmt.Errorf("process_session: resize %s: %w", id, err)
	}
	return item.poll(), nil
}

func (m *Manager) Stop(ctx context.Context, id string) (snapshot, error) {
	item, err := m.get(id)
	if err != nil {
		return snapshot{}, err
	}
	item.mu.Lock()
	if item.status == "running" {
		item.stopRequested = true
		item.cancel()
	}
	item.mu.Unlock()
	select {
	case <-item.done:
	case <-ctx.Done():
		return snapshot{}, ctx.Err()
	case <-time.After(2 * time.Second):
		_ = item.killFn()
		<-item.done
	}
	return item.poll(), nil
}

func (m *Manager) List() []snapshot {
	m.mu.Lock()
	m.pruneLocked()
	items := make([]*process, 0, len(m.items))
	for _, item := range m.items {
		items = append(items, item)
	}
	m.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].started.Before(items[j].started) })
	out := make([]snapshot, 0, len(items))
	for _, item := range items {
		item.mu.Lock()
		status, code, started, ended, incomplete := item.status, item.exitCode, item.started, item.ended, item.outputIncomplete
		pattern, port, readyAt := item.readyPattern, item.readyPort, item.readyAt
		readyValid := item.readyValid
		exited := item.exited.Load()
		item.mu.Unlock()
		duration := time.Since(started)
		if !ended.IsZero() {
			duration = ended.Sub(started)
		}
		s := snapshot{ID: item.id, Status: status, Command: append([]string(nil), item.command...), Workdir: item.workdir, DurationMS: duration.Milliseconds(), PTY: item.pty}
		if incomplete {
			s.OutputIncomplete = true
			s.OutputWarning = processOutputWarning
		}
		if status != "running" && code >= 0 {
			s.ExitCode = &code
		}
		if status == "running" && exited {
			s.Status = "exited_draining"
			s.OutputPending, s.OutputWarning = true, processOutputPendingWarning
			if code >= 0 {
				s.ExitCode = &code
			}
		}
		if !readyAt.IsZero() {
			s.Ready = s.Status == "running" && readyValid
			s.ReadyPattern, s.ReadyPort, s.ReadyAt = pattern, port, readyAt.Format(time.RFC3339Nano)
		}
		s.describeState()
		out = append(out, s)
	}
	return out
}

func (m *Manager) get(id string) (*process, error) {
	if id == "" {
		return nil, errors.New("process_session: id is required")
	}
	m.mu.Lock()
	item := m.items[id]
	m.mu.Unlock()
	if item == nil {
		return nil, fmt.Errorf("process_session: unknown id %q", id)
	}
	return item, nil
}

func (m *Manager) pruneLocked() {
	if len(m.items) <= maxHistory {
		return
	}
	var finished []*process
	for _, item := range m.items {
		if !item.running() {
			finished = append(finished, item)
		}
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].ended.Before(finished[j].ended) })
	for len(m.items) > maxHistory && len(finished) > 0 {
		finished[0].dropLogs()
		delete(m.items, finished[0].id)
		finished = finished[1:]
	}
}

func (p *process) running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status == "running"
}

func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	items := make([]*process, 0, len(m.items))
	for _, item := range m.items {
		items = append(items, item)
	}
	m.mu.Unlock()
	for _, item := range items {
		item.mu.Lock()
		if item.status == "running" {
			item.stopRequested = true
			item.cancel()
		}
		item.mu.Unlock()
	}
	for _, item := range items {
		select {
		case <-item.done:
		case <-time.After(2 * time.Second):
			_ = item.killFn()
		}
		item.dropLogs()
	}
}
