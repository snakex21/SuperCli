package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"supercli/internal/llm"
	"supercli/internal/system/bgcmd"
	"supercli/internal/tools"
)

// Every ctx_execute runs under the monitor. Its timeout_ms is the
// foreground wait (arguments unchanged), the runner gets only a backstop
// beyond the ceiling, and a coordinator with workers waits at most coordinatorForeground.
func TestPlanCommandForegroundWait(t *testing.T) {
	cfg := bgcmd.CurrentConfig()
	backstop := cfg.Ceiling + time.Minute
	orch := &Loop{route: RouteCoordinator, orchestrator: true}
	worker := &Loop{}
	for _, tc := range []struct {
		l    *Loop
		args string
		want time.Duration
	}{
		{orch, `{"command":["gradlew","build"],"timeout_ms":3600000}`, coordinatorForeground},
		{orch, `{"command":["gradlew","build"],"timeout_ms":30000}`, 30 * time.Second},
		{worker, `{"command":["zig","build"],"timeout_ms":900000}`, 15 * time.Minute},
		{worker, `{"command":["zig","build"]}`, cfg.ForegroundDefault},
		{worker, `{"command":["zig","build"],"timeout_ms":99999999999}`, cfg.Ceiling},
	} {
		plan, ok := tc.l.planCommand("ctx_execute", json.RawMessage(tc.args))
		if !ok || plan.foreground != tc.want || plan.backstop != backstop || string(plan.args) != tc.args {
			t.Fatalf("%s -> ok=%v foreground=%s backstop=%s args=%s, want %s/%s, args unchanged", tc.args, ok, plan.foreground, plan.backstop, plan.args, tc.want, backstop)
		}
	}
	if _, ok := worker.planCommand("file_read", json.RawMessage(`{"path":"x"}`)); ok {
		t.Fatal("only commands are monitored")
	}
	withWorkers := &Loop{route: RouteCoordinator}
	withWorkers.backgroundActive.Store(2)
	if plan, _ := withWorkers.planCommand("ctx_execute", json.RawMessage(`{"command":["x"],"timeout_ms":600000}`)); plan.foreground != coordinatorForeground {
		t.Fatal("a coordinator with running workers must not block on a long command")
	}
}

// A long build is not killed: it continues in the background, the turn ends,
// a worker report arrives meanwhile, and the completion notification comes
// once, with its exit code.
func TestLongCoordinatorBuildContinuesInTheBackground(t *testing.T) {
	saved := coordinatorForeground
	coordinatorForeground = 150 * time.Millisecond
	defer func() { coordinatorForeground = saved }()
	release := make(chan struct{})
	reg := tools.NewRegistry()
	reg.MustRegister(tools.Tool{Name: "ctx_execute", Description: "run", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) {
			select {
			case <-release:
			case <-ctx.Done():
				return tools.Result{Err: ctx.Err()}, ctx.Err()
			}
			return tools.Result{Text: `{"stdout":"BUILD SUCCESSFUL","exit_code":0}`}, nil
		}})
	reg.MarkAlwaysOn("ctx_execute")
	p := &stubProvider{name: "coord", scripts: [][]llm.Delta{
		callStep(tcall("b1", "ctx_execute", `{"command":["gradlew","build"],"timeout_ms":3600000}`)),
		say("The build runs in the background."),
	}}
	l, err := NewLoop(LoopConfig{Provider: p, Registry: reg, MaxSteps: 4})
	if err != nil {
		t.Fatal(err)
	}
	l.orchestrator = true
	begin := time.Now()
	answer := runTurnText(t, l, "zbuduj projekt")
	if took := time.Since(begin); took > 5*time.Second || !strings.Contains(answer, "background") {
		t.Fatalf("the turn waited for the build (%s): %q", took, answer)
	}
	if !requestContains(p.reqs[1], "<background-command>") {
		t.Fatal("the model did not get the background handle")
	}
	// A worker report while the build runs is delivered at once.
	l.DeliverWorkerReport(context.Background(), "<task-notification>\n<task-id>worker-1</task-id>\n<agent>code</agent>\n<status>completed</status>\n<summary>done</summary>\n</task-notification>")
	if !messagesContain(l, "worker-1") {
		t.Fatal("a worker report waited for the background build")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for !messagesContain(l, "<background-command-notification>") {
		if time.Now().After(deadline) {
			t.Fatal("no completion notification")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	count := 0
	for _, m := range l.Messages {
		if strings.Contains(m.Content, "<background-command-notification>") {
			count++
			if !strings.Contains(m.Content, "<exit-code>0</exit-code>") || !strings.Contains(m.Content, "BUILD SUCCESSFUL") {
				t.Fatalf("notification = %q", m.Content)
			}
		}
	}
	if count != 1 {
		t.Fatalf("%d completion notifications, want 1", count)
	}
}

func messagesContain(l *Loop, text string) bool {
	l.backgroundMu.Lock()
	defer l.backgroundMu.Unlock()
	for _, m := range l.Messages {
		if strings.Contains(m.Content, text) {
			return true
		}
	}
	return false
}

// Audited 25-minute block: the workers were started by an earlier run (their
// loop is not this run's). The conversation-wide count decides.
func TestCommandPlanCountsWorkersOfEarlierRuns(t *testing.T) {
	newRun := &Loop{route: RouteCoordinator}
	args := json.RawMessage(`{"command":["gradlew","runClient"],"timeout_ms":2400000}`)
	if plan, _ := newRun.planCommand("ctx_execute", args); plan.foreground != 40*time.Minute {
		t.Fatalf("no workers anywhere: the command's own wait applies, got %s", plan.foreground)
	}
	running := 3
	newRun.SetConversationWorkers(func() int { return running })
	if plan, _ := newRun.planCommand("ctx_execute", args); plan.foreground != coordinatorForeground {
		t.Fatal("workers of an earlier run did not shorten the coordinator's foreground wait")
	}
	if newRun.ConversationActiveWorkers() != 3 {
		t.Fatalf("conversation workers = %d", newRun.ConversationActiveWorkers())
	}
	running = 0
	newRun.backgroundActive.Store(1)
	if newRun.ConversationActiveWorkers() != 1 {
		t.Fatal("this loop's own workers must count even when the host reports none")
	}
}

// Audit: a failed or timed-out background command kept only the error text;
// the output tail (what says why) was lost. Handles stay unique across app
// restarts (the counter restarts at 1).
func TestBackgroundCommandReportKeepsOutputTailOnFailure(t *testing.T) {
	text := `{"exit_code":2,"output":"compiling...\nerror: undefined symbol zig_main"}`
	report := backgroundCommandReport("bgcmd-1-abc", "zig build", tools.Result{Text: text}, errors.New("exit status 2"), time.Minute)
	for _, want := range []string{"<status>failed</status>", "<exit-code>2</exit-code>", "undefined symbol zig_main", "error: exit status 2"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}
	report = backgroundCommandReport("bgcmd-2-abc", "zig build", tools.Result{Text: "step 41/90"}, context.DeadlineExceeded, time.Hour)
	if !strings.Contains(report, "<status>timeout</status>") || !strings.Contains(report, "step 41/90") {
		t.Fatalf("timeout report:\n%s", report)
	}
	long := strings.Repeat("ż", 3000) + "END"
	report = backgroundCommandReport("bgcmd-3-abc", "x", tools.Result{Text: long}, errors.New("boom"), time.Second)
	if !utf8.ValidString(report) || !strings.Contains(report, "END") {
		t.Fatal("tail cut broke UTF-8 or lost the end")
	}
}

// The measured failure: a worker's 15-minute build hit its timeout, was
// killed and its output lost. Now the command moves to the background, the
// worker's answer waits without any model call, the completion arrives as a
// notification and the next (third) model call sees the exit code and output.
func TestWorkerLongCommandMovesToBackgroundAndItsResultIsDelivered(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	reg := tools.NewRegistry()
	reg.MustRegister(tools.Tool{Name: "ctx_execute", Description: "run", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return tools.Result{Err: ctx.Err()}, ctx.Err()
			}
			return tools.Result{Text: `{"stdout":"All 412 tests passed","exit_code":0}`}, nil
		}})
	reg.MarkAlwaysOn("ctx_execute")
	p := &stubProvider{name: "worker", scripts: [][]llm.Delta{
		callStep(tcall("c1", "ctx_execute", `{"command":["python","check.py","gui-build"],"timeout_ms":100}`)),
		say("The build runs in the background; waiting for it."),
		say("Build finished: all tests passed."),
	}}
	l, err := NewLoop(LoopConfig{Provider: p, Registry: reg, MaxSteps: 6})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), workerRunKey{}, true)
	events, err := l.Run(ctx, "zbuduj gui")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	var text strings.Builder
	waiting := make(chan struct{})
	go func() {
		// Hold the command until the worker is waiting idle for it, then
		// make sure no model call happens while it keeps running quietly.
		<-waiting
		time.Sleep(300 * time.Millisecond)
		close(release)
	}()
	signalled := false
	for ev := range events {
		switch e := ev.(type) {
		case MessageEvent:
			text.WriteString(e.Text)
		case DelegatedWaitEvent:
			if e.Waiting && !signalled {
				signalled = true
				if n := int(atomic.LoadInt32(&p.calls)); n != 2 {
					t.Errorf("model calls before the idle wait = %d, want 2", n)
				}
				close(waiting)
			}
		case ErrorEvent:
			t.Fatalf("run error: %v", e.Err)
		}
	}
	if !signalled {
		t.Fatal("the worker's answer did not wait for its background command")
	}
	if n := int(atomic.LoadInt32(&p.calls)); n != 3 {
		t.Fatalf("model calls = %d, want 3 (no polling while the command ran)", n)
	}
	if !requestContains(p.reqs[1], "<background-command>") {
		t.Fatal("the model did not get the background handle")
	}
	last := p.reqs[2]
	if !requestContains(last, "<background-command-notification>") || !requestContains(last, "<exit-code>0</exit-code>") ||
		!requestContains(last, "All 412 tests passed") {
		t.Fatal("the completion (exit code and output) was not delivered to the worker")
	}
	if !strings.Contains(text.String(), "all tests passed") {
		t.Fatalf("answer %q", text.String())
	}
}

// The owning worker run ends (Stop) while its command runs in the
// background: the command is stopped, with a note in the worker's history.
func TestWorkerRunEndStopsItsBackgroundCommand(t *testing.T) {
	killed := make(chan struct{})
	reg := tools.NewRegistry()
	reg.MustRegister(tools.Tool{Name: "ctx_execute", Description: "run", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) {
			<-ctx.Done()
			close(killed)
			return tools.Result{Err: ctx.Err()}, ctx.Err()
		}})
	reg.MarkAlwaysOn("ctx_execute")
	p := &stubProvider{name: "worker", scripts: [][]llm.Delta{
		callStep(tcall("c1", "ctx_execute", `{"command":["zig","build"],"timeout_ms":50}`)),
		say("waiting"),
	}}
	l, err := NewLoop(LoopConfig{Provider: p, Registry: reg, MaxSteps: 4})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), workerRunKey{}, true))
	defer cancel()
	events, err := l.Run(ctx, "build")
	if err != nil {
		t.Fatal(err)
	}
	for ev := range events {
		if e, ok := ev.(DelegatedWaitEvent); ok && e.Waiting {
			cancel()
		}
	}
	select {
	case <-killed:
	case <-time.After(5 * time.Second):
		t.Fatal("the command outlived its worker run")
	}
}

// The watchdog covers a command in the foreground too. Before, a call with
// a long timeout_ms (or the 30-minute default) held the turn for that long
// even when the command was plainly hung; now it moves to the background as
// soon as the same data-derived thresholds find it unusual, and the answer
// carries the alert's facts.
func TestHungForegroundCommandMovesToTheBackgroundEarly(t *testing.T) {
	saved := bgcmd.CurrentConfig()
	bgcmd.SetConfig(bgcmd.Config{HangQuiet: 300 * time.Millisecond, WatchEvery: 25 * time.Millisecond})
	t.Cleanup(func() { bgcmd.SetConfig(saved) })
	release := make(chan struct{})
	defer close(release)
	reg := tools.NewRegistry()
	reg.MustRegister(tools.Tool{Name: "ctx_execute", Description: "run", Schema: `{"type":"object"}`,
		Fn: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) {
			select { // silent, no CPU: waits for a lock that never frees
			case <-release:
			case <-ctx.Done():
				return tools.Result{Err: ctx.Err()}, ctx.Err()
			}
			return tools.Result{Text: `{"stdout":"done","exit_code":0}`}, nil
		}})
	reg.MarkAlwaysOn("ctx_execute")
	p := &stubProvider{name: "solo", scripts: [][]llm.Delta{
		callStep(tcall("h1", "ctx_execute", `{"command":["python","server.py"],"timeout_ms":3600000}`)),
		say("It looks hung; I moved on."),
	}}
	l, err := NewLoop(LoopConfig{Provider: p, Registry: reg, MaxSteps: 4})
	if err != nil {
		t.Fatal(err)
	}
	if plan, _ := l.planCommand("ctx_execute", json.RawMessage(`{"command":["x"],"timeout_ms":3600000}`)); plan.foreground != time.Hour {
		t.Fatalf("setup: foreground wait %s, want the call's hour", plan.foreground)
	}
	begin := time.Now()
	answer := runTurnText(t, l, "uruchom serwer")
	if took := time.Since(begin); took > 20*time.Second || !strings.Contains(answer, "moved on") {
		t.Fatalf("the turn waited for the hung command (%s): %q", took, answer)
	}
	for _, want := range []string{"<background-command>", "Moved to the background after", "before its foreground wait of 1h00m ended", "watchdog found the run unusual", "<kind>looks_hung</kind>", "has not stopped it"} {
		if !requestContains(p.reqs[1], want) {
			t.Fatalf("the model's answer lacks %q", want)
		}
	}
}
