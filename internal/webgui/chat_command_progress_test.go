package webgui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/bgcmd"
)

type silentCommandProgressProvider struct {
	command    []string
	timeoutMS  int
	stall      bool
	calls      atomic.Int32
	toolResult string
	resumed    chan struct{}
}

func (p *silentCommandProgressProvider) Name() string { return "silent-command-progress" }

func (p *silentCommandProgressProvider) Complete(ctx context.Context, messages []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n := p.calls.Add(1)
	if n > 2 {
		return nil, errors.New("fixture command was unexpectedly retried")
	}
	out := make(chan llm.Delta, 2)
	if n == 1 {
		raw, err := json.Marshal(map[string]any{"command": p.command, "timeout_ms": p.timeoutMS})
		if err != nil {
			return nil, err
		}
		out <- llm.Delta{ToolCall: &llm.ToolCall{ID: "silent-command", Name: "ctx_execute", Arguments: string(raw)}}
		out <- llm.Delta{FinishReason: "tool_calls"}
	} else {
		for _, message := range messages {
			if message.Role == llm.RoleTool && message.ToolCallID == "silent-command" {
				p.toolResult = message.TextOnly().Content
			}
		}
		close(p.resumed)
		if p.stall {
			return stalledWebProvider{}.Complete(ctx, messages, nil)
		}
		out <- llm.Delta{Content: "silent command finished", Usage: &llm.Usage{Input: 7, Output: 3}}
		out <- llm.Delta{FinishReason: "stop"}
	}
	close(out)
	return out, nil
}

// A manual clock advances only when the test asks: process startup and stream
// scheduling must not consume the model budget on a loaded machine.
type commandProgressClock struct {
	mu       sync.Mutex
	now      time.Time
	deadline time.Time
	active   bool
	c        chan time.Time
}

func (c *commandProgressClock) timer(d time.Duration) modelProgressTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.c = make(chan time.Time, 1)
	c.active, c.deadline = true, c.now.Add(d)
	return modelProgressTimer{C: c.c, Stop: c.stop, Reset: c.reset}
}

func (c *commandProgressClock) stop() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	wasActive := c.active
	c.active = false
	return wasActive
}

func (c *commandProgressClock) reset(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	wasActive := c.active
	c.active, c.deadline = true, c.now.Add(d)
	return wasActive
}

func (c *commandProgressClock) advance(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	if c.active && !c.now.Before(c.deadline) {
		c.active = false
		c.c <- c.now
		return true
	}
	return false
}

// Observe wire events only after runStream has updated its watchdog state.
// Reading ResponseRecorder concurrently with the handler would itself race.
type commandProgressRecorder struct {
	*httptest.ResponseRecorder
	called, returned     chan struct{}
	callOnce, returnOnce sync.Once
}

func (r *commandProgressRecorder) Write(p []byte) (int, error) {
	n, err := r.ResponseRecorder.Write(p)
	if strings.Contains(string(p), `"type":"tool_call"`) {
		r.callOnce.Do(func() { close(r.called) })
	}
	if strings.Contains(string(p), `"type":"tool_result"`) {
		r.returnOnce.Do(func() { close(r.returned) })
	}
	return n, err
}

// waitEngineBackgroundIdle waits until no loop of the engine has a
// background command or worker left: its report is saved and its gates are
// released. Cmd.View().Ended is earlier than that (the report is delivered
// after Finish), and a save landing in the data directory while t.TempDir is
// removed fails the test ("directory not empty", Linux CI).
func waitEngineBackgroundIdle(t *testing.T, e *Engine, deadline time.Time) {
	t.Helper()
	for {
		active := 0
		e.bgMu.Lock()
		for _, bg := range e.bg {
			bg.mu.Lock()
			for loop := range bg.loops {
				active += loop.ActiveBackgroundWorkers()
			}
			if bg.live != nil {
				if _, seen := bg.loops[bg.live]; !seen {
					active += bg.live.ActiveBackgroundWorkers()
				}
			}
			bg.mu.Unlock()
		}
		e.bgMu.Unlock()
		if active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("background work still active (%d) after the command ended", active)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitCommandProgress(t *testing.T, done <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("timeout waiting for %s", label)
	}
}

// The native command stays silent on a local HTTP socket beyond the model's
// idle limit. Exercise the actual GUI handler, command runner, checkpoint and
// durable completion path, with no model service or network polling.
func TestChatSilentCommandDoesNotConsumeModelProgressTimeout(t *testing.T) {
	t.Parallel()
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("native curl is unavailable")
	}
	for _, mode := range []string{"complete", "stalled-model-after-command", "stop", "explicit-command-deadline"} {
		t.Run(mode, func(t *testing.T) {
			srv := newTestServer(t, false)
			srv.eng.setHome(t.TempDir())
			if _, err := srv.eng.sessionStore(); err != nil {
				t.Fatal(err)
			}
			if _, err := srv.eng.newLoop(); err != nil {
				t.Fatal(err)
			}
			const modelIdle = 200 * time.Millisecond
			entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var enterOnce, cancelOnce, releaseOnce sync.Once
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				enterOnce.Do(func() { close(entered) })
				select {
				case <-r.Context().Done():
					cancelOnce.Do(func() { close(canceled) })
				case <-release:
					_, _ = w.Write([]byte("command-proof"))
				}
			}))
			t.Cleanup(target.Close)
			provider := &silentCommandProgressProvider{
				command: []string{curl, "--disable", "--noproxy", "*", "--silent", "--show-error", target.URL},
				stall:   mode == "stalled-model-after-command", resumed: make(chan struct{}),
			}
			if mode == "explicit-command-deadline" {
				provider.timeoutMS = int((4 * modelIdle).Milliseconds())
			}
			srv.eng.mu.Lock()
			clock := &commandProgressClock{}
			srv.eng.prov, srv.eng.cfg.Timeout = provider, modelIdle
			srv.eng.newProgressTimer = clock.timer
			srv.eng.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			finished := make(chan struct{})
			recorder := &commandProgressRecorder{ResponseRecorder: httptest.NewRecorder(), called: make(chan struct{}), returned: make(chan struct{})}
			t.Cleanup(func() {
				cancel()
				srv.eng.stopChatRuns()
				releaseOnce.Do(func() { close(release) })
				waitCommandProgress(t, finished, "silent command cleanup")
			})
			request := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"prompt":"Execute the fixture command once.","turn_id":"silent-command-progress"}`)).WithContext(ctx)
			go func() {
				defer close(finished)
				srv.handleChat(recorder, request)
			}()
			if mode == "explicit-command-deadline" {
				// timeout_ms is the foreground wait, not a kill (background
				// commands, 2026-12): the turn continues with a handle while
				// the command keeps running; nothing about it is lost.
				waitCommandProgress(t, finished, "explicit command deadline")
				if provider.calls.Load() != 2 || !strings.Contains(provider.toolResult, "<background-command>") {
					t.Fatalf("the command past its timeout_ms did not move to the background: calls=%d result=%q body=%s", provider.calls.Load(), provider.toolResult, recorder.Body.String())
				}
				select {
				case <-canceled:
					t.Fatal("the command was killed at its timeout_ms")
				default:
				}
				// Let it finish (it holds a checkpoint lease) before the
				// temporary directories are removed.
				releaseOnce.Do(func() { close(release) })
				id := provider.toolResult[strings.Index(provider.toolResult, "<id>")+4 : strings.Index(provider.toolResult, "</id>")]
				deadline := time.Now().Add(10 * time.Second)
				for cmd := bgcmd.Get(id); cmd != nil && !cmd.View().Ended; {
					if time.Now().After(deadline) {
						t.Fatal("the background command did not finish after its server answered")
					}
					time.Sleep(20 * time.Millisecond)
				}
				waitEngineBackgroundIdle(t, srv.eng, deadline)
				// The checkpoint turn lease is released shortly after the
				// command's tool call returns; wait for it, not a fixed time.
				for {
					locks, _ := filepath.Glob(filepath.Join(srv.eng.dataDir, "checkpoints", "*", "leases", "*.lock"))
					free := true
					for _, lock := range locks {
						if os.Remove(lock) != nil {
							free = false
						}
					}
					if free {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("the checkpoint lease of the background command was not released")
					}
					time.Sleep(20 * time.Millisecond)
				}
			} else {
				waitCommandProgress(t, entered, "silent native command")
				waitCommandProgress(t, recorder.called, "tool dispatch processed by watchdog")
				// Cross four entire model budgets with the native command silent.
				// A watchdog that was not paused would fire here.
				if clock.advance(4 * modelIdle) {
					t.Fatal("model watchdog remained armed during native command")
				}
				select {
				case <-finished:
					t.Fatalf("GUI interrupted a running command: %s", recorder.Body.String())
				default:
				}
				if mode == "stop" {
					stop := httptest.NewRecorder()
					srv.handleSyncStop(stop, httptest.NewRequest(http.MethodPost, "/api/sync/stop", strings.NewReader(`{"turn_id":"silent-command-progress"}`)))
					if stop.Code != http.StatusOK {
						t.Fatalf("Stop: %d %s", stop.Code, stop.Body.String())
					}
					waitCommandProgress(t, finished, "Stop after silent command")
					waitCommandProgress(t, canceled, "native command socket closed")
					if provider.calls.Load() != 1 {
						t.Fatal("Stop resumed the model")
					}
				} else {
					releaseOnce.Do(func() { close(release) })
					waitCommandProgress(t, provider.resumed, "model resumed with retained tool result")
					if provider.stall {
						waitCommandProgress(t, recorder.returned, "tool result processed by watchdog")
						if clock.advance(modelIdle - time.Nanosecond) {
							t.Fatal("resumed model did not receive a fresh inactivity budget")
						}
						if !clock.advance(time.Nanosecond) {
							t.Fatal("model watchdog did not resume after command")
						}
					}
					waitCommandProgress(t, finished, "command and model completion")
					if provider.calls.Load() != 2 || !strings.Contains(provider.toolResult, "command-proof") {
						t.Fatalf("command result lost or repeated: calls=%d result=%q", provider.calls.Load(), provider.toolResult)
					}
				}
			}
			body := recorder.Body.String()
			if mode == "stalled-model-after-command" {
				if !strings.Contains(body, "provider produced no model progress") {
					t.Fatalf("model watchdog did not resume after command: %s", body)
				}
			} else if strings.Contains(body, "provider produced no model progress") {
				t.Fatalf("tool execution was treated as provider inactivity: %s", body)
			}
			if mode == "complete" || mode == "explicit-command-deadline" {
				if !strings.Contains(body, `"type":"done"`) || !strings.Contains(body, "silent command finished") {
					t.Fatalf("missing normal terminal response: %s", body)
				}
			}
			receipt := httptest.NewRecorder()
			srv.handleChatCompletion(receipt, httptest.NewRequest(http.MethodGet, "/api/chat/completion?id=silent-command-progress", nil))
			var completion struct {
				SessionID string `json:"session_id"`
				Accepted  bool   `json:"accepted"`
			}
			if receipt.Code != http.StatusOK || json.Unmarshal(receipt.Body.Bytes(), &completion) != nil || !completion.Accepted || completion.SessionID == "" {
				t.Fatalf("conversation completion lost: status=%d body=%s", receipt.Code, receipt.Body.String())
			}
			if srv.eng.HasActiveWork() {
				t.Fatal("finished command left active work behind")
			}
		})
	}
}
