package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

// Which coordinator commands go through the background fallback, and with
// which timeout (the runaway limit unless a shorter one was asked).
func TestCoordinatorCommandsUseTheBackgroundFallback(t *testing.T) {
	timeout := func(raw json.RawMessage) int64 {
		var a struct {
			TimeoutMS int64 `json:"timeout_ms"`
		}
		_ = json.Unmarshal(raw, &a)
		return a.TimeoutMS
	}
	orch := &Loop{route: RouteCoordinator, orchestrator: true}
	for _, tc := range []struct {
		args string
		bg   bool
		want int64
	}{
		{`{"command":["gradlew","build"],"timeout_ms":3600000}`, true, 3600000},
		{`{"command":["gradlew","build"]}`, true, coordinatorRunawayMS},
		{`{"command":["gradlew","build"],"timeout_ms":99999999}`, true, coordinatorRunawayMS},
		{`{"command":["gradlew","build"],"timeout_ms":30000}`, false, 30000},
	} {
		got, bg := orch.capCoordinatorCommand("ctx_execute", json.RawMessage(tc.args))
		if bg != tc.bg || timeout(got) != tc.want {
			t.Fatalf("%s -> background=%v timeout=%d, want %v/%d", tc.args, bg, timeout(got), tc.bg, tc.want)
		}
	}
	withWorkers := &Loop{route: RouteCoordinator}
	withWorkers.backgroundActive.Store(2)
	if _, bg := withWorkers.capCoordinatorCommand("ctx_execute", json.RawMessage(`{"command":["x"],"timeout_ms":600000}`)); !bg {
		t.Fatal("a coordinator with running workers keeps long commands in the foreground")
	}
	plain := &Loop{route: RouteCoordinator}
	if _, bg := plain.capCoordinatorCommand("ctx_execute", json.RawMessage(`{"command":["x"],"timeout_ms":600000}`)); bg {
		t.Fatal("a plain coordinator's (or a worker's) command was changed")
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
// loop is not this run's), so this run's own count was 0 and a 40-minute
// command stayed in the foreground with orchestrator mode off. The
// conversation-wide count decides now.
func TestCommandCapCountsWorkersOfEarlierRuns(t *testing.T) {
	newRun := &Loop{route: RouteCoordinator}
	if _, bg := newRun.capCoordinatorCommand("ctx_execute", json.RawMessage(`{"command":["gradlew","runClient"],"timeout_ms":2400000}`)); bg {
		t.Fatal("no workers anywhere: the command must stay as it was")
	}
	running := 3
	newRun.SetConversationWorkers(func() int { return running })
	if _, bg := newRun.capCoordinatorCommand("ctx_execute", json.RawMessage(`{"command":["gradlew","runClient"],"timeout_ms":2400000}`)); !bg {
		t.Fatal("workers of an earlier run did not move the long command to the background")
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
	seen := map[string]bool{}
	backgroundCommandSeq.Store(0)
	for i := 0; i < 50; i++ {
		h := backgroundCommandHandle()
		if seen[h] {
			t.Fatal("duplicate handle", h)
		}
		seen[h] = true
	}
	backgroundCommandSeq.Store(0) // an app restart
	if seen[backgroundCommandHandle()] {
		t.Fatal("a restarted counter reused a handle")
	}
}
