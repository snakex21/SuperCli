// Package processsession provides bounded, workspace-scoped long-running
// command sessions. It complements ctx_execute: short commands remain cheaper
// there, while servers, watchers and interactive programs can be started once
// and awaited on completion or inspected without restarting them.
package processsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"supercli/internal/system/windowautomation"
	"supercli/internal/tools/core"
	"supercli/internal/tools/ctxexec"
	"supercli/internal/tools/sandbox"
)

const (
	maxHistory     = 12
	maxBufferBytes = 64 << 10
	maxPollBytes   = 12 << 10
	maxWriteBytes  = 16 << 10
)

// Tool owns process sessions for one workspace.
type Tool struct {
	BaseDir           string
	DataDir           string
	Manager           *Manager
	captureScreenshot func(context.Context, json.RawMessage) (core.Result, error)
	windowMu          sync.Mutex
	windowGates       map[windowautomation.Identity]*windowProcessGate
	runWindow         func(context.Context, *windowautomation.Process, windowautomation.Request) (windowautomation.Result, error)
}

// New preserves the one-argument workspace constructor. The optional dataDir
// keeps snapshots beside the application data rather than inside a user project.
func New(baseDir string, dataDir ...string) *Tool {
	portableDir := baseDir
	if len(dataDir) > 0 && strings.TrimSpace(dataDir[0]) != "" {
		portableDir = dataDir[0]
	}
	return &Tool{BaseDir: baseDir, DataDir: portableDir, Manager: NewManager(baseDir)}
}

func (t *Tool) Spec() core.Tool {
	return core.Tool{
		Name:        "process_session",
		Description: "Start a persistent server/watcher/command/GUI once; reuse its id across turns until exit, stop or app close. timeout_ms 0/omitted: no runtime limit. Start waits up to 500 ms for early exits; yield_ms:0 skips that wait. Start is not proof of readiness: wait_ready blocks on a ready_pattern log regex, optionally checks a local ready_port once after matching; no polling. ready_at is historical. wait blocks until exit, at most wait_ms (default 15 min), and returns early when the process looks hung (no output, no CPU); poll is for diagnostics. Write input, resize PTY, stop, list or screenshot its owned window. On Windows, inspect_window returns bounded accessibility elements; click/type use element_id without moving the mouse or injecting keys. type replaces the field value. effect_observed verifies the immediate value/expansion; avoid re-inspecting solely to repeat that check. Unsupported controls fail without a physical-input fallback; do not repeat rejected menu expansion blindly. process_id targets an already running external program; never takes the user's mouse or keyboard. Launch the executable directly: detached shell launchers do not prove child liveness. One-shot commands use ctx_execute. pty=true merges streams. start reports active_sessions and machine_load (no fixed cap: stop sessions you no longer need). Results show the newest output; a longer log is kept in full behind read_output.",
		Schema:      fmt.Sprintf(`{"type":"object","properties":{"action":{"type":"string","enum":["start","wait","wait_ready","poll","write","resize","stop","list","screenshot","inspect_window","click","type"]},"id":{"type":"string"},"command":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":32},"workdir":{"type":"string"},"env":{"type":"array","items":{"type":"string"},"maxItems":32,"description":"Optional KEY=VALUE entries"},"timeout_ms":{"type":"integer","minimum":0,"maximum":%d,"default":0,"description":"0/omitted: run until exit or stop; positive: optional lifetime in ms"},"ready_pattern":{"type":"string","maxLength":512,"description":"wait_ready: regex in stdout OR stderr; retained logs count; process must still be running"},"ready_port":{"type":"integer","minimum":1,"maximum":65535,"description":"Optional single TCP check on 127.0.0.1 AFTER log match; no retries"},"ready_timeout_ms":{"type":"integer","minimum":0,"default":0,"description":"Optional wait deadline only; does not kill the process"},"wait_ms":{"type":"integer","minimum":0,"default":0,"description":"wait: longest wait in ms (0: 15 min, max 2 h); returns a still-running snapshot, never kills"},"yield_ms":{"type":"integer","minimum":0,"maximum":1500,"default":500,"description":"Startup completion wait only; default 500 ms, 0 skips early-exit observation"},"input":{"type":"string","maxLength":16384},"newline":{"type":"boolean","default":true},"pty":{"type":"boolean","default":false,"description":"Attach a real pseudo-terminal; stdout and stderr are merged"},"heavy":{"type":"boolean","description":"start: CPU-heavy build/test/bench; waits while another worker holds bench_slot. Default: detected."},"visible":{"type":"boolean","default":false,"description":"start: GUI opens minimized without focus by default; true only when the user wants to see it"},"columns":{"type":"integer","minimum":20,"maximum":500,"default":100},"rows":{"type":"integer","minimum":5,"maximum":200,"default":30},"process_id":{"type":"integer","minimum":1,"description":"External running process, instead of id"},"window_id":{"type":"string","maxLength":32,"description":"Exact top-level window within the selected process; inspect_window returns it"},"element_id":{"type":"string","maxLength":64,"description":"Opaque id returned by inspect_window; stale ids fail"},"text":{"type":"string","maxLength":16384,"description":"type: replace accessible field value; no physical typing or clipboard"},"window_title":{"type":"string","maxLength":512,"description":"Optional title within the owned process for screenshot"},"attach":{"type":"boolean","default":false,"description":"Screenshot preview is automatic; true only for model pixel analysis"},"image_detail":{"type":"string","enum":["auto","original"]}},"required":["action"]}`, ctxexec.MaxTimeoutMS),
		Fn:          t.Execute,
		Approval:    t.approval,
	}
}

// approval runs the destructive command guard on a started command and on
// text written into a running session (a shell typed into is still a shell).
func (t *Tool) approval(_ context.Context, raw json.RawMessage) (*core.ApprovalRequest, error) {
	var p params
	if json.Unmarshal(raw, &p) != nil {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(p.Action)) {
	case "start":
		if len(p.Command) > 0 {
			return core.CommandApproval("process_session", p.Command, sandbox.CheckCommand(p.Command, t.BaseDir, p.Workdir))
		}
	case "write":
		if strings.TrimSpace(p.Input) != "" {
			return core.CommandApproval("process_session", []string{p.Input}, sandbox.CheckShellText(p.Input, t.BaseDir, p.Workdir))
		}
	}
	return nil, nil
}

type params struct {
	Action         string   `json:"action"`
	ID             string   `json:"id"`
	Command        []string `json:"command"`
	Workdir        string   `json:"workdir"`
	Env            []string `json:"env"`
	TimeoutMS      int      `json:"timeout_ms"`
	YieldMS        *int     `json:"yield_ms"`
	Input          string   `json:"input"`
	Newline        *bool    `json:"newline"`
	PTY            bool     `json:"pty"`
	Visible        bool     `json:"visible"`
	Columns        int      `json:"columns"`
	Rows           int      `json:"rows"`
	WindowTitle    string   `json:"window_title"`
	Attach         bool     `json:"attach"`
	ImageDetail    string   `json:"image_detail"`
	ReadyPattern   string   `json:"ready_pattern"`
	ReadyPort      int      `json:"ready_port"`
	ReadyTimeoutMS int      `json:"ready_timeout_ms"`
	WaitMS         int      `json:"wait_ms"`
	ProcessID      int      `json:"process_id"`
	WindowID       string   `json:"window_id"`
	ElementID      string   `json:"element_id"`
	Text           string   `json:"text"`
}

func (t *Tool) Execute(ctx context.Context, raw json.RawMessage) (core.Result, error) {
	var p params
	if err := json.Unmarshal(raw, &p); err != nil {
		return core.Result{Err: fmt.Errorf("process_session: bad args: %w", err)}, nil
	}
	if t.Manager == nil {
		return core.Result{Err: errors.New("process_session: manager unavailable")}, nil
	}
	p.Action = strings.ToLower(strings.TrimSpace(p.Action))
	var (
		out any
		err error
	)
	switch p.Action {
	case "start":
		out, err = t.Manager.start(ctx, p)
	case "wait":
		out, err = t.Manager.WaitBounded(ctx, strings.TrimSpace(p.ID), waitLimit(p.WaitMS))
	case "wait_ready":
		out, err = t.Manager.WaitReady(ctx, strings.TrimSpace(p.ID), p.ReadyPattern, p.ReadyPort, p.ReadyTimeoutMS)
	case "poll":
		out, err = t.Manager.Poll(strings.TrimSpace(p.ID))
	case "write":
		newline := true
		if p.Newline != nil {
			newline = *p.Newline
		}
		out, err = t.Manager.Write(strings.TrimSpace(p.ID), p.Input, newline)
	case "resize":
		out, err = t.Manager.Resize(strings.TrimSpace(p.ID), p.Columns, p.Rows)
	case "stop":
		out, err = t.Manager.Stop(ctx, strings.TrimSpace(p.ID))
	case "list":
		out = t.Manager.List()
	case "screenshot":
		if p.ID == "" && p.ProcessID != 0 {
			return t.externalScreenshot(ctx, p)
		}
		return t.screenshot(ctx, p)
	case "inspect_window", "click", "type":
		return t.windowAction(ctx, p, raw)
	default:
		err = fmt.Errorf("process_session: unknown action %q", p.Action)
	}
	if err != nil {
		if snap, ok := out.(snapshot); !ok || snap.ID == "" {
			return core.Result{Err: err}, nil
		}
	}
	if snap, ok := out.(snapshot); ok && snap.ID != "" {
		if item, getErr := t.Manager.get(snap.ID); getErr == nil {
			_, outTotal, _ := item.stdout.spilled()
			_, errTotal, _ := item.stderr.spilled()
			snap.FullLogBytes = outTotal + errTotal
			out = snap
		}
	}
	data, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		return core.Result{Err: fmt.Errorf("process_session: marshal: %w", marshalErr)}, nil
	}
	result := core.Result{Text: string(data), Err: err}
	if snap, ok := out.(snapshot); ok {
		result.CommandKey = snap.CommandKey
		result.Execution = snap.Execution
		if result.Err == nil && p.Action != "stop" {
			result.Err = snap.commandFailure()
		}
		if result.Err == nil && len(data) > core.ModelOutputInlineBytes {
			result.ModelPreview = snap.modelPreview()
		}
		if full := t.Manager.fullLogResult(snap); full != "" {
			// Early lines left the memory window: the full log from disk goes
			// behind the read_output handle (output_store.go).
			result.RetainedText = full
			if result.ModelPreview == "" && result.Err == nil {
				result.ModelPreview = snap.modelPreview()
				if result.ModelPreview == "" {
					result.ModelPreview = string(data)
				}
			}
		}
	}
	return result, nil
}

// fullLogCap bounds what one result stores from a spilled log (the output
// store holds 16 MiB in all); the log file itself keeps everything.
const fullLogCap = 8 << 20

// fullLogResult is the snapshot with the complete stdout and stderr read
// from the spilled log files, or "" when nothing spilled.
func (m *Manager) fullLogResult(snap snapshot) string {
	item, err := m.get(snap.ID)
	if err != nil {
		return ""
	}
	outPath, outTotal, _ := item.stdout.spilled()
	errPath, errTotal, _ := item.stderr.spilled()
	if outPath == "" && errPath == "" {
		return ""
	}
	full := snap
	full.FullLogBytes = outTotal + errTotal
	full.ActiveSessions, full.MachineLoad = 0, ""
	out, lostOut, _ := item.stdout.fullLog(fullLogCap)
	errOut, lostErr, _ := item.stderr.fullLog(fullLogCap)
	if item.pty {
		out = stripTerminalControl(out)
	}
	full.Stdout, full.Stderr = strings.ToValidUTF8(string(out), "?"), strings.ToValidUTF8(string(errOut), "?")
	full.OmittedOut, full.OmittedErr = lostOut, lostErr
	data, err := json.Marshal(full)
	if err != nil {
		return ""
	}
	return string(data)
}

func (t *Tool) Close() {
	if t != nil && t.Manager != nil {
		t.Manager.Close()
	}
}

type Manager struct {
	baseDir string
	mu      sync.Mutex
	nextID  atomic.Uint64
	items   map[string]*process
	closed  bool
}

func NewManager(baseDir string) *Manager {
	return &Manager{baseDir: baseDir, items: make(map[string]*process)}
}

type process struct {
	id          string
	command     []string
	commandKey  *[32]byte
	environment [32]byte
	startOrder  uint64
	execution   *core.ExecutionEvidence
	workdir     string
	stdin       io.WriteCloser
	stdout      *streamBuffer
	stderr      *streamBuffer
	streams     sync.WaitGroup
	closeOutput func()
	done        chan struct{}
	cancel      context.CancelFunc
	waitFn      func() (int, error)
	killFn      func() error
	resizeFn    func(int, int) error
	pty         bool
	pid         int
	windowBirth uint64
	// Output draining may keep status=running after OS exit. Capture ownership
	// ends as soon as the native waiter observes exit, not when pipes finish.
	exited atomic.Bool

	mu               sync.Mutex
	started          time.Time
	ended            time.Time
	exitCode         int
	errText          string
	status           string
	stopRequested    bool
	outputIncomplete bool
	stdoutCursor     int64
	stderrCursor     int64
	readyPattern     string
	readyPort        int
	readyAt          time.Time
	readyValid       bool
}

type snapshot struct {
	Execution        *core.ExecutionEvidence `json:"-"`
	CommandKey       *[32]byte               `json:"-"`
	ID               string                  `json:"id"`
	Status           string                  `json:"status"`
	Command          []string                `json:"command,omitempty"`
	Workdir          string                  `json:"workdir,omitempty"`
	ExitCode         *int                    `json:"exit_code,omitempty"`
	DurationMS       int64                   `json:"duration_ms"`
	Stdout           string                  `json:"stdout,omitempty"`
	Stderr           string                  `json:"stderr,omitempty"`
	OmittedOut       int64                   `json:"omitted_stdout_bytes,omitempty"`
	OmittedErr       int64                   `json:"omitted_stderr_bytes,omitempty"`
	Error            string                  `json:"error,omitempty"`
	PTY              bool                    `json:"pty,omitempty"`
	OutputIncomplete bool                    `json:"output_incomplete,omitempty"`
	OutputPending    bool                    `json:"output_pending,omitempty"`
	OutputWarning    string                  `json:"output_warning,omitempty"`
	StatusSummary    string                  `json:"status_summary,omitempty"`
	Ready            bool                    `json:"ready"`
	ReadyPattern     string                  `json:"ready_pattern,omitempty"`
	ReadyPort        int                     `json:"ready_port,omitempty"`
	// ReadyAt is the last historical observation, never a current-health claim.
	ReadyAt string `json:"ready_at,omitempty"`
	// A bounded wait that returned before exit: why, whether the process
	// looks hung, and the CPU it has used (wait_bound.go).
	WaitNote string `json:"wait_note,omitempty"`
	Hung     bool   `json:"hung,omitempty"`
	CPUMS    int64  `json:"cpu_ms,omitempty"`
	// start: running sessions of this workspace (this one included) and the
	// machine load, as facts; no fixed cap refuses a start.
	ActiveSessions int    `json:"active_sessions,omitempty"`
	MachineLoad    string `json:"machine_load,omitempty"`
	// The output outgrew the memory window: the full log is kept on disk and
	// the complete text is behind this result's read_output handle.
	FullLogBytes int64 `json:"full_log_bytes,omitempty"`
}

// Managing a process successfully is not evidence that its command succeeded.
// Keep the structured snapshot for the UI and expose failed exits through the
// same concise diagnostic path as ctx_execute. Listing/stopping is management.
func (s snapshot) commandFailure() error {
	if s.Status != "failed" && s.Status != "timeout" && !((s.Status == "done" || s.Status == "exited_draining") && s.ExitCode != nil && *s.ExitCode != 0) {
		return nil
	}
	code := -1
	if s.ExitCode != nil {
		code = *s.ExitCode
	}
	if s.Status == "timeout" {
		code = ctxexec.ExitTimeout
	}
	result := ctxexec.Result{ExitCode: code, Error: s.Error, DurationMS: s.DurationMS, Stdout: s.Stdout, Stderr: s.Stderr, TruncatedStdout: s.OmittedOut > 0, TruncatedStderr: s.OmittedErr > 0, OutputIncomplete: s.OutputIncomplete || s.OutputPending, OutputWarning: s.OutputWarning}
	capture := ""
	summary := result.FailureSummary()
	if s.OutputIncomplete || s.OutputPending {
		if s.OutputPending {
			capture = " output_pending=true"
		} else {
			capture = " output_incomplete=true"
		}
		summary += "\n" + s.OutputWarning
	}
	return core.SelfContainedErr(fmt.Errorf("process_session %s%s: %s", s.ID, capture, summary))
}
