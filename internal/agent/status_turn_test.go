package agent

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

func TestIsStatusQuestion(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		want   bool
	}{
		{"i jak idzie?", true},
		{"jak idzie", true},
		{"co tam?", true},
		{"Status?", true},
		{"ok, jaki jest status?", true},
		{"How's it going?", true},
		{"any updates?", true},
		{"progress?", true},
		{"i jak idzie? kontynuuj", false},
		{"co tam, wznów worker-306", false},
		{"status bar fix", false},
		{"update the readme", false},
		{"napraw build", false},
		{"jak działa ten kod?", false},
		{"jak idzie praca nad tym wielkim refaktorem modułu zapisu świata", false},
		{"", false},
		// Review 1.0.39: mixed status + instruction, and status words used
		// in an ordinary question, are normal messages (never blocked).
		{"status: przetestuj build", false},
		{"jak tam, napisz testy do parsera", false},
		{"what's the status of the build, deploy it", false},
		{"jak idzie? i przy okazji zbadaj błąd", false},
		{"co tam jest w pliku config.go?", false},
		{"jak tam działa ta funkcja?", false},
		{"status of the deploy", false},
		{"jak idzie budowanie? popraw testy", false},
		{"jak idzie z tym?", true},
		{"how is it going so far?", true},
		{"no i co tam", true},
	} {
		if got := isStatusQuestion(tc.prompt); got != tc.want {
			t.Errorf("isStatusQuestion(%q) = %v, want %v", tc.prompt, got, tc.want)
		}
	}
}

type statusTurnFixture struct {
	coordinator *stubProvider
	child       *stubProvider
	parent      *Loop
	task        *AgentTool
	writer      *recordingWriter
}

func newStatusTurnFixture(t *testing.T, coordinatorScripts, childScripts [][]llm.Delta) statusTurnFixture {
	t.Helper()
	reg := tools.NewRegistry()
	coordinator := &stubProvider{name: "anthropic-coordinator", scripts: coordinatorScripts}
	writer := &recordingWriter{}
	parent, err := NewLoop(LoopConfig{Provider: coordinator, Registry: reg, Writer: writer, MaxSteps: 8})
	if err != nil {
		t.Fatal(err)
	}
	// Workers on another backend than the coordinator, as in the reported
	// session (Claude coordinator, GPT workers).
	child := &stubProvider{name: "openai-worker", scripts: childScripts}
	specs := NewSubAgentRegistry()
	MustRegisterAll(specs, BuiltinSubAgents())
	task, err := NewAgentTool(specs, parent, reg, child, nil, NewLoop)
	if err != nil {
		t.Fatal(err)
	}
	task.WorkerProvider = child
	reg.MustRegister(task.Spec())
	reg.MustRegister(NewSendMessageToolFor(task).Spec())
	reg.MustRegister(NewTaskStopTool(task.Workers).Spec())
	reg.MarkAlwaysOn("task")
	reg.MarkAlwaysOn("send_message")
	reg.MarkAlwaysOn("task_stop")
	return statusTurnFixture{coordinator: coordinator, child: child, parent: parent, task: task, writer: writer}
}

func runTurnText(t *testing.T, l *Loop, prompt string) string {
	t.Helper()
	events, err := l.Run(context.Background(), prompt)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	done := false
	for ev := range events {
		switch ev := ev.(type) {
		case MessageEvent:
			text.WriteString(ev.Text)
		case DoneEvent:
			done = true
		case ErrorEvent:
			t.Errorf("run error: %v", ev.Err)
		}
	}
	if !done {
		t.Fatalf("turn %q did not complete", prompt)
	}
	return text.String()
}

// The 1.0.39 session: workers exist (one done, then failed with "context
// canceled"), the user asks only "i jak idzie?", and the coordinator answered
// by resuming the worker and starting another. The turn carries the workers'
// states and the guidance as request-only facts, so the model answers with a
// status; no completion check pushes the answer into more work. Nothing is
// refused for the wording: the guard is the model reading the facts.
func TestStatusQuestionCarriesWorkerStatesAsFacts(t *testing.T) {
	f := newStatusTurnFixture(t,
		[][]llm.Delta{
			// Turn 1: the user's real request starts a worker.
			{{ToolCall: &llm.ToolCall{ID: "t1", Name: "task", Arguments: `{"agent":"code","prompt":"add hostile mobs to the overworld"}`}, FinishReason: "tool_calls"}},
			{{Content: "Delegated to worker-1.", FinishReason: "stop"}},
			// Turn 2 ("i jak idzie?"): the model answers from the facts.
			{{Content: "Status: worker-1 nie dokończył zadania (context canceled). Mogę go wznowić, jeśli chcesz.", FinishReason: "stop"}},
		},
		[][]llm.Delta{{{Content: "HOSTILE_MOBS_PARTIAL: spider done", FinishReason: "stop"}}},
	)
	runTurnText(t, f.parent, "Dodaj pająka, szkielet i creepera w zwykłym świecie.")
	workers := f.task.Workers.List()
	if len(workers) != 1 {
		t.Fatalf("setup: workers = %d, want 1", len(workers))
	}
	w := workers[0]
	w.setState(func(w *Worker) { w.Status, w.LastError = "failed", "context canceled" })
	coordinatorCalls := atomic.LoadInt32(&f.coordinator.calls)

	answer := runTurnText(t, f.parent, "i jak idzie?")

	if got := len(f.task.Workers.List()); got != 1 {
		t.Fatalf("status question created a worker: workers = %d, want 1", got)
	}
	if s := w.Snapshot(); s.Runs != 1 || s.Status != "failed" {
		t.Fatalf("status question resumed the worker: runs=%d status=%s", s.Runs, s.Status)
	}
	// One request, no completion check pass even though the answer admits
	// unfinished work.
	if got := atomic.LoadInt32(&f.coordinator.calls) - coordinatorCalls; got != 1 {
		t.Fatalf("status turn coordinator calls = %d, want 1", got)
	}
	first := f.coordinator.reqs[coordinatorCalls]
	if !requestContains(first, "[status question") || !requestContains(first, "worker-1 (code) failed, runs 1") || !requestContains(first, "context canceled") {
		t.Fatal("status turn request does not carry the workers' current states")
	}
	if !requestContains(first, "was not asked for") {
		t.Fatal("status turn request does not say that no new work was asked for")
	}
	if !strings.Contains(answer, "Status: worker-1") {
		t.Fatalf("answer is not a status report: %q", answer)
	}
	for _, m := range f.writer.messages {
		if strings.Contains(m.Content, "[completion check]") {
			t.Fatal("completion check pushed a status answer into more work")
		}
	}
}

// A message the phrase lists read as a status question or small talk may
// still mean work in context ("dzięki" after the coordinator offered a
// resume, "co tam?" after a plan). Delegation calls in such a turn run: the
// old refusal blocked them and the user had to repeat themselves.
func TestStatusOrSmallTalkTurnDoesNotRefuseDelegation(t *testing.T) {
	for _, prompt := range []string{"i jak idzie?", "dzięki", "hej", "status?"} {
		t.Run(prompt, func(t *testing.T) {
			f := newStatusTurnFixture(t,
				[][]llm.Delta{
					{{ToolCall: &llm.ToolCall{ID: "t1", Name: "task", Arguments: `{"agent":"code","prompt":"add hostile mobs"}`}, FinishReason: "tool_calls"}},
					{{Content: "Delegated to worker-1.", FinishReason: "stop"}},
					{
						{ToolCall: &llm.ToolCall{ID: "s1", Name: "send_message", Arguments: `{"to":"worker-1","message":"continue with the skeleton"}`}},
						{ToolCall: &llm.ToolCall{ID: "s2", Name: "task", Arguments: `{"agent":"code","prompt":"add a creeper texture"}`}, FinishReason: "tool_calls"},
					},
					{{Content: "Wznowiłem worker-1 i dodałem worker-2.", FinishReason: "stop"}},
				},
				[][]llm.Delta{
					{{Content: "spider done", FinishReason: "stop"}},
					{{Content: "skeleton done", FinishReason: "stop"}},
					{{Content: "creeper texture done", FinishReason: "stop"}},
				},
			)
			runTurnText(t, f.parent, "Dodaj moby.")
			w := f.task.Workers.List()[0]
			w.setState(func(w *Worker) { w.Status, w.LastError = "failed", "context canceled" })
			calls := atomic.LoadInt32(&f.coordinator.calls)
			runTurnText(t, f.parent, prompt)
			for _, m := range f.coordinator.reqs[calls+1] {
				if m.Role == llm.RoleTool && strings.Contains(m.Content, "refused") {
					t.Fatalf("%q: a delegation call was refused: %q", prompt, m.Content)
				}
			}
			if got := len(f.task.Workers.List()); got != 2 {
				t.Fatalf("%q: workers = %d, want 2 (the new task ran)", prompt, got)
			}
			if s := w.Snapshot(); s.Runs != 2 {
				t.Fatalf("%q: worker-1 runs = %d, want 2 (resumed)", prompt, s.Runs)
			}
		})
	}
}

// In a user turn the coordinator decides which workers to stop, like resumes
// (5fb003fa): the code no longer reads the message for the worker's number
// and an imperative from a word list. Any wording - a general "stop them
// all", a pronoun, another language, even a sentence a word list would have
// read as a question - leaves the call to the model; a wrong stop is
// resumable.
func TestUserTurnStopsAnyWorkerTheCoordinatorPicks(t *testing.T) {
	workers := map[string][2]string{
		"worker-7":  {"running", ""},
		"worker-12": {"running", ""},
		"worker-30": {WorkerStatusPausedLoop, ""},
	}
	for _, prompt := range []string{
		"zatrzymaj je wszystkie",
		"stop them all",
		"wystarczy, dzięki",
		"ten od testów niech przestanie",
		"czy możesz zatrzymać 7?",
		"halt everything except the docs worker",
		"stop worrying about worker-7",
		"worker-7 wznów",
		"nie zatrzymuj worker-12, resztę tak",
		"ok",
	} {
		l := resumeLoop(prompt, workers)
		for id := range workers {
			tc := llm.ToolCall{Name: "task_stop", Arguments: fmt.Sprintf(`{"task_id":%q}`, id)}
			if r := l.wakeResumeRefusal(tc); r != "" {
				t.Errorf("%q: stop of %s refused: %q", prompt, id, r)
			}
		}
	}
}

// Without a user message (an automatic turn) stopping a running worker
// stays refused by this gate; a paused one is the coordinator's decision.
func TestAutomaticTurnStopNeedsTheUser(t *testing.T) {
	l := resumeLoop("", map[string][2]string{"worker-7": {"running", ""}, "worker-8": {WorkerStatusPausedLoop, ""}})
	l.wakeTurnForRun = true
	if r := l.wakeResumeRefusal(llm.ToolCall{Name: "task_stop", Arguments: `{"task_id":"worker-7"}`}); !strings.Contains(r, "automatic turn") {
		t.Fatalf("automatic turn stopped a running worker: %q", r)
	}
	if r := l.wakeResumeRefusal(llm.ToolCall{Name: "task_stop", Arguments: `{"task_id":"worker-8"}`}); r != "" {
		t.Fatalf("automatic turn refused to stop a paused worker: %q", r)
	}
}
