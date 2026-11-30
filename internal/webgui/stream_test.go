package webgui

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"supercli/internal/agent"
	"supercli/internal/llm"
)

func TestShouldQueuePreflightWaitsForFirstProjectTurn(t *testing.T) {
	if !shouldQueuePreflight(nil) {
		t.Fatal("fresh session should retain lazy project context")
	}
	history := []llm.Message{
		{Role: llm.RoleUser, Content: "hello"},
		{Role: llm.RoleAssistant, Content: "hi"},
	}
	if !shouldQueuePreflight(history) {
		t.Fatal("first project turn should receive repository preflight")
	}
	history = append(history,
		llm.Message{Role: llm.RoleUser, Content: "inspect project files"},
		llm.Message{Role: llm.RoleAssistant, Content: "done"},
	)
	if shouldQueuePreflight(history) {
		t.Fatal("preflight must not repeat after a project turn")
	}
}

func TestShouldQueuePreflightRecognizesPromotedAndMultimodalHistory(t *testing.T) {
	for _, message := range []llm.Message{
		{Role: llm.RoleUser, Content: "cześć\n\nRepo state (auto-collected):\nbranch: main"},
		{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: llm.PartTypeText, Text: "hello\n\nRepo state (auto-collected):\nbranch: main"}}},
	} {
		if shouldQueuePreflight([]llm.Message{message}) {
			t.Fatal("previous project context was collected again after promotion or attachment")
		}
	}
}

type stalledWebProvider struct{}

func (stalledWebProvider) Name() string { return "stalled" }

func (stalledWebProvider) Complete(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	ch := make(chan llm.Delta)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

type failAfterToolWebProvider struct{ calls int }

func (p *failAfterToolWebProvider) Name() string { return "fail-after-tool" }

func (p *failAfterToolWebProvider) Complete(context.Context, []llm.Message, []llm.ToolDef) (<-chan llm.Delta, error) {
	p.calls++
	ch := make(chan llm.Delta, 3)
	if p.calls == 1 {
		ch <- llm.Delta{ToolCall: &llm.ToolCall{ID: "list", Name: "list_dir", Arguments: `{"path":""}`}}
		ch <- llm.Delta{FinishReason: "tool_calls", Usage: &llm.Usage{Input: 10, Output: 2, Total: 12}}
	} else {
		ch <- llm.Delta{Err: errors.New("upstream failed after tool")}
	}
	close(ch)
	return ch, nil
}

func TestToWireEvent_Message(t *testing.T) {
	w, keep := toWireEvent(agent.MessageEvent{Text: "hello"})
	if !keep {
		t.Fatal("message event should be kept")
	}
	if w.Type != "message" || w.Text != "hello" {
		t.Errorf("got %+v", w)
	}
}

func TestToWireEvent_ReasoningUsesDedicatedChannel(t *testing.T) {
	w, keep := toWireEvent(agent.ReasoningEvent{Text: "plan"})
	if !keep || w.Type != "reasoning" || w.Text != "plan" {
		t.Fatalf("wire reasoning = %+v keep=%v", w, keep)
	}
}

func TestToWireEvent_ToolCall(t *testing.T) {
	w, keep := toWireEvent(agent.ToolCallEvent{Name: "write_file", Args: `{"path":"x"}`, ID: "t1"})
	if !keep {
		t.Fatal("tool_call should be kept")
	}
	if w.Type != "tool_call" || w.Name != "write_file" || w.ID != "t1" {
		t.Errorf("got %+v", w)
	}
}

func TestToWireEvent_ToolResultWithError(t *testing.T) {
	w, _ := toWireEvent(agent.ToolResultEvent{ID: "t1", Err: errors.New("boom")})
	if w.Type != "tool_result" || w.Err != "boom" {
		t.Errorf("got %+v", w)
	}
}

func TestToWireEvent_ToolResultSuccess(t *testing.T) {
	w, _ := toWireEvent(agent.ToolResultEvent{ID: "t1", Output: "ok"})
	if w.Err != "" || w.Output != "ok" {
		t.Errorf("expected no error, got %+v", w)
	}
}

func TestToWireEvent_Done(t *testing.T) {
	w, keep := toWireEvent(agent.DoneEvent{Model: "completed-model", Usage: agent.Usage{Input: 10, Output: 5, Total: 15}})
	if !keep || w.Type != "done" {
		t.Fatalf("got %+v keep=%v", w, keep)
	}
	if w.TokIn != 10 || w.TokOut != 5 || w.TokTotal != 15 {
		t.Errorf("usage mismatch: %+v", w)
	}
	if w.Model != "completed-model" {
		t.Fatalf("completed turn lost its own model: %+v", w)
	}
	// No cache/reasoning reported → both omitted.
	if w.CacheHitPct != 0 || w.ReasoningTok != 0 {
		t.Errorf("expected zero observability, got %+v", w)
	}
}

func TestToWireEvent_DoneObservability(t *testing.T) {
	w, _ := toWireEvent(agent.DoneEvent{Usage: agent.Usage{Input: 2000, Output: 100, Total: 2100, Cached: 1500, Reasoning: 80}})
	if w.CacheHitPct != 75 {
		t.Errorf("cache-hit%% = %d, want 75", w.CacheHitPct)
	}
	if w.TokCached != 1500 {
		t.Errorf("tok_cached = %d, want 1500", w.TokCached)
	}
	if w.ReasoningTok != 80 {
		t.Errorf("reasoning = %d, want 80", w.ReasoningTok)
	}
}

func TestToWireEvent_Worker(t *testing.T) {
	w, keep := toWireEvent(agent.WorkerNotificationEvent{TaskID: "t1", Agent: "general", Status: "done", Summary: "did it", Text: "full report"})
	if !keep || w.Type != "worker" {
		t.Fatalf("got %+v keep=%v", w, keep)
	}
	if w.ID != "t1" || w.Name != "general" || w.Status != "done" || w.Output != "did it" || w.Text != "full report" {
		t.Errorf("worker fields: %+v", w)
	}
}

func TestToWireEvent_WorkerProgress(t *testing.T) {
	w, keep := toWireEvent(agent.WorkerProgressEvent{
		TaskID: "worker-1", Agent: "explore", Kind: "tool_call", CallID: "call-2",
		Tool: "search_code", Args: `{"query":"worker"}`,
	})
	if !keep || w.Type != "worker_progress" {
		t.Fatalf("got %+v keep=%v", w, keep)
	}
	if w.ID != "worker-1" || w.Name != "explore" || w.Kind != "tool_call" ||
		w.CallID != "call-2" || w.Tool != "search_code" {
		t.Errorf("worker progress fields: %+v", w)
	}
}

func TestToWireEvent_DraftUsed(t *testing.T) {
	w, keep := toWireEvent(agent.DraftUsedEvent{Decision: "accepted", DraftModel: "small", VerifierModel: "big", Savings: 42})
	if !keep || w.Type != "notice" {
		t.Fatalf("got %+v keep=%v", w, keep)
	}
	for _, want := range []string{"accepted", "small", "big", "42"} {
		if !strings.Contains(w.Text, want) {
			t.Errorf("draft notice missing %q: %q", want, w.Text)
		}
	}
}

func TestToWireEvent_MessagesHidden(t *testing.T) {
	w, keep := toWireEvent(agent.MessagesHiddenEvent{Count: 3, Reason: "budget"})
	if !keep || w.Type != "notice" || !strings.Contains(w.Text, "3") || !strings.Contains(w.Text, "budget") {
		t.Errorf("got %+v keep=%v", w, keep)
	}
}

func TestToWireEvent_Error(t *testing.T) {
	w, _ := toWireEvent(agent.ErrorEvent{Err: errors.New("failed")})
	if w.Type != "error" || w.Err != "failed" {
		t.Errorf("got %+v", w)
	}
}

func TestToWireEvent_ErrorNil(t *testing.T) {
	// Defensive: an ErrorEvent with a nil Err must not panic.
	w, _ := toWireEvent(agent.ErrorEvent{})
	if w.Type != "error" || w.Err != "" {
		t.Errorf("got %+v", w)
	}
}

func TestToWireEvent_Reflection(t *testing.T) {
	w, keep := toWireEvent(agent.ReflectionEvent{Step: 3, Text: "thinking"})
	if !keep || w.Type != "reflection" || w.Step != 3 {
		t.Errorf("got %+v keep=%v", w, keep)
	}
}

func TestToWireEvent_Compact(t *testing.T) {
	w, keep := toWireEvent(agent.AutoCompactEvent{Reason: "auto", Removed: 4, Window: 16384})
	if !keep || w.Type != "compact" {
		t.Fatalf("got %+v", w)
	}
	if !strings.Contains(w.Text, "auto") || !strings.Contains(w.Text, "4") {
		t.Errorf("compact text missing detail: %q", w.Text)
	}
}

func TestWireEvent_Marshal(t *testing.T) {
	w := wireEvent{Type: "message", Text: "hi"}
	b := w.marshal()
	s := string(b)
	if !strings.Contains(s, `"type":"message"`) || !strings.Contains(s, `"text":"hi"`) {
		t.Errorf("marshal output: %s", s)
	}
	// Omitempty: a bare message must not carry tool/usage fields.
	if strings.Contains(s, "tok_total") || strings.Contains(s, `"name"`) {
		t.Errorf("expected omitted empty fields, got %s", s)
	}
}

func TestMessageCoalescerPreservesSemanticBoundaries(t *testing.T) {
	var got []wireEvent
	c := messageCoalescer{emit: func(ev wireEvent) { got = append(got, ev) }}
	now := time.Unix(1, 0)
	push := func(ev wireEvent) bool { now = now.Add(time.Millisecond); return c.pushAt(ev, now) }
	if push(wireEvent{Type: "message", Text: "one"}) || len(got) != 1 || c.Pending() {
		t.Fatal("first chunk must be emitted without a timer")
	}
	if !push(wireEvent{Type: "message", Text: " two"}) {
		t.Fatal("following chunk must start batch")
	}
	if push(wireEvent{Type: "message", Text: " three"}) || len(got) != 1 {
		t.Fatal("following chunks should coalesce")
	}
	if push(wireEvent{Type: "reasoning", Text: "why"}) {
		t.Fatal("first reasoning chunk must be immediate")
	}
	if len(got) != 3 || got[1].Text != " two three" || got[2].Text != "why" {
		t.Fatalf("%+v", got)
	}
	push(wireEvent{Type: "reasoning", Text: " now"})
	push(wireEvent{Type: "tool_call", Name: "search_code"})
	push(wireEvent{Type: "message", Text: "answer"})
	if len(got) != 6 || got[3].Text != " now" || got[4].Type != "tool_call" || got[5].Text != "answer" || c.Pending() {
		t.Fatalf("event order changed: %+v", got)
	}
}

func TestReasoningFallbackSentenceLivesInTheUILanguageCatalog(t *testing.T) {
	// The server announces the token count; the browser localizes this
	// sentence. Guard both halves of that contract.
	for _, name := range []string{"stream.go", "stream_run.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(src), "tokens, but the provider") || strings.Contains(string(src), "tokenow rozumowania") {
			t.Errorf("%s builds the reasoning fallback sentence in Go; it belongs in assets/locales", name)
		}
	}
	forEachEmbeddedGUILanguageCatalog(t, func(t *testing.T, catalog map[string]string) {
		value := catalog["reasoning.noSummary"]
		if strings.TrimSpace(value) == "" {
			t.Fatal("missing reasoning.noSummary")
		}
		// A plural message ("one {... # token ...} other {... # tokens ...}")
		// shows the count as "#" in every form.
		if !strings.Contains(value, "other {") || strings.Count(value, "#") < 2 {
			t.Errorf("reasoning.noSummary must be a plural message showing the token count as #: %q", value)
		}
	})
}

func TestRunStreamStopsAfterSemanticProgressTimeout(t *testing.T) {
	srv := newTestServer(t, false)
	id := seedWebSession(t, srv, srv.eng.Home(), "Existing")
	srv.eng.mu.Lock()
	srv.eng.prov = stalledWebProvider{}
	srv.eng.cfg.Timeout = 40 * time.Millisecond
	srv.eng.mu.Unlock()

	started := time.Now()
	err := srv.eng.runStream(context.Background(), "hello", id, "", func(wireEvent) {})
	if err == nil || !strings.Contains(err.Error(), "no model progress") {
		t.Fatalf("runStream error = %v, want semantic progress timeout", err)
	}
	// The provider stalls forever: returning at all proves the 40 ms
	// progress timeout ended the run. The bound only catches a hang (1 s
	// failed in a loaded full run that also counted the session setup).
	if elapsed := time.Since(started); elapsed > completionHangBound {
		t.Fatalf("progress timeout took too long: %s", elapsed)
	}
}

func TestRunStreamPersistsTelemetryForFailedTurn(t *testing.T) {
	srv := newTestServer(t, false)
	srv.eng.mu.Lock()
	srv.eng.prov = &failAfterToolWebProvider{}
	srv.eng.mu.Unlock()

	sessionID := ""
	err := srv.eng.runStream(context.Background(), "inspect project files", "", "", func(ev wireEvent) {
		if ev.Type == "session" {
			sessionID = ev.SessionID
		}
	})
	if err != nil {
		t.Fatalf("runStream: %v", err)
	}
	if sessionID == "" {
		t.Fatal("missing session id")
	}
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	turns, err := store.ReadTurnSummaries(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("failed turn telemetry = %+v", turns)
	}
	if turns[0].Steps != 2 || turns[0].Input != 10 || turns[0].Output != 2 || turns[0].ToolCalls != 1 {
		t.Fatalf("failed turn summary = %+v", turns[0])
	}
}

// diagProbeProvider reproduces the exact failure mix that made the
// original loops invisible in telemetry: a no-match search, a broken
// tool call, then an upstream error.
type diagProbeProvider struct{ calls int }

func (p *diagProbeProvider) Name() string { return "diag-probe" }

func (p *diagProbeProvider) Complete(_ context.Context, _ []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	p.calls++
	ch := make(chan llm.Delta, 4)
	switch p.calls {
	case 1:
		ch <- llm.Delta{ToolCall: &llm.ToolCall{ID: "s1", Name: "search_code", Arguments: `{"query":"zz9_not_here_42_","max":5}`}}
		ch <- llm.Delta{FinishReason: "tool_calls"}
	case 2:
		ch <- llm.Delta{ToolCall: &llm.ToolCall{ID: "r1", Name: "read_lines", Arguments: `{"path":"C:\\definitely\\not\\here\\ghost.md","start":1,"end":5}`}}
		ch <- llm.Delta{FinishReason: "tool_calls"}
	default:
		ch <- llm.Delta{Err: errors.New("boom after probes")}
	}
	close(ch)
	return ch, nil
}

// TestRunStreamPersistsToolDiag is the end-to-end guard for the
// tool_diag_json column: a run that no-match-searches, breaks a tool
// call and then dies must leave a signature in the DB — without it,
// every such run looked identical to a healthy one and the loops
// could only be found by dumping transcripts.
func TestRunStreamPersistsToolDiag(t *testing.T) {
	srv := newTestServer(t, false)
	srv.eng.mu.Lock()
	srv.eng.prov = &diagProbeProvider{}
	srv.eng.mu.Unlock()

	sessionID := ""
	err := srv.eng.runStream(context.Background(), "probe the project", "", "", func(ev wireEvent) {
		if ev.Type == "session" {
			sessionID = ev.SessionID
		}
	})
	// Provider errors surface as ErrorEvent (channel close returns nil);
	// the terminal kind is what must land in the diag, not the return value.
	if err != nil {
		t.Fatalf("runStream: %v", err)
	}
	if sessionID == "" {
		t.Fatal("missing session id")
	}
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	turns, err := store.ReadTurnSummaries(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	diag := turns[0].ToolDiag
	if diag.NoOpSearches != 1 {
		t.Errorf("noop searches = %d, want 1 (diag=%+v)", diag.NoOpSearches, diag)
	}
	if diag.Failures["read_lines"] != 1 {
		t.Errorf("read_lines failures = %d, want 1 (diag=%+v)", diag.Failures["read_lines"], diag)
	}
	if diag.Messages["read_lines"] == "" {
		t.Errorf("read_lines failure message missing (diag=%+v)", diag)
	}
	if !strings.Contains(diag.Terminal, "boom after probes") {
		t.Errorf("terminal = %q, want boom after probes", diag.Terminal)
	}
}

func TestMessageCoalescerSparsePacketsNeedNoTimer(t *testing.T) {
	var got []wireEvent
	c := messageCoalescer{emit: func(ev wireEvent) { got = append(got, ev) }}
	now := time.Unix(1, 0)
	for _, text := range []string{"Zażółć ", "😀 ", "中文"} {
		if c.pushAt(wireEvent{Type: "message", Text: text}, now) || c.Pending() {
			t.Fatal("sparse packet was delayed")
		}
		now = now.Add(50 * time.Millisecond)
	}
	if len(got) != 3 || got[0].Text+got[1].Text+got[2].Text != "Zażółć 😀 中文" {
		t.Fatal(got)
	}
}

func TestMessageCoalescerDenseBurstUsesPreviousEmissionDeadline(t *testing.T) {
	var got []wireEvent
	c := messageCoalescer{emit: func(ev wireEvent) { got = append(got, ev) }}
	now := time.Unix(1, 0)
	c.pushAt(wireEvent{Type: "message", Text: "first"}, now)
	if !c.pushAt(wireEvent{Type: "message", Text: " second"}, now.Add(time.Millisecond)) {
		t.Fatal("dense batch missing")
	}
	if delay := c.delayAt(now.Add(time.Millisecond)); delay != messageCoalesceWindow-time.Millisecond {
		t.Fatalf("delay=%v", delay)
	}
	c.pushAt(wireEvent{Type: "message", Text: " third"}, now.Add(2*time.Millisecond))
	if c.pushAt(wireEvent{Type: "message", Text: " fourth"}, now.Add(messageCoalesceWindow)) || c.Pending() {
		t.Fatal("deadline did not flush")
	}
	if len(got) != 2 || got[1].Text != " second third fourth" {
		t.Fatal(got)
	}
	if c.delayAt(now.Add(50*time.Millisecond)) != 0 {
		t.Fatal("expired deadline renewed")
	}
	c.pushAt(wireEvent{Type: "message", Text: strings.Repeat("x", messageCoalesceBytes)}, now.Add(messageCoalesceWindow+time.Millisecond))
	if c.Pending() || len(got) != 3 {
		t.Fatal("large burst not flushed")
	}
}

func TestMessageCoalescerKeepsReasoningCountWithoutText(t *testing.T) {
	var got []wireEvent
	c := messageCoalescer{emit: func(ev wireEvent) { got = append(got, ev) }}
	now := time.Unix(1, 0)
	c.pushAt(wireEvent{Type: "message", Text: "first"}, now)
	c.pushAt(wireEvent{Type: "message", Text: " tail"}, now.Add(time.Millisecond))
	c.pushAt(wireEvent{Type: "reasoning", ReasoningTok: 42}, now.Add(2*time.Millisecond))
	if len(got) != 3 || got[1].Text != " tail" || got[2].ReasoningTok != 42 || c.Pending() {
		t.Fatal(got)
	}
}
