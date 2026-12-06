package agent

import (
	"context"
	"strings"
	"sync"
	"testing"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

// gatedReportWriter holds the first worker report inside AppendMessage, so the
// idle delivery owns the conversation for as long as the test wants.
type gatedReportWriter struct {
	recordingWriter
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (w *gatedReportWriter) AppendMessage(ctx context.Context, msg llm.Message) error {
	if msg.Name == llm.WorkerNotificationName {
		w.once.Do(func() {
			close(w.entered)
			<-w.release
		})
	}
	return w.recordingWriter.AppendMessage(ctx, msg)
}

// A user message sent while a finished worker's report is being saved to the
// idle conversation waits for that save; it is not refused as "still
// finishing the previous run" (1-2 CPU stress of the webgui attachment race).
func TestRunWaitsForIdleReportDelivery(t *testing.T) {
	writer := &gatedReportWriter{entered: make(chan struct{}), release: make(chan struct{})}
	provider := makeScriptedProvider("Answered.")
	loop, err := NewLoop(LoopConfig{Provider: provider, Registry: tools.NewRegistry(), Writer: writer})
	if err != nil {
		t.Fatal(err)
	}
	deliver := loop.backgroundDelivery(context.Background())
	delivered := make(chan struct{})
	go func() {
		defer close(delivered)
		deliver(context.Background(), "<task-notification>IDLE_REPORT</task-notification>")
	}()
	<-writer.entered

	type started struct {
		events <-chan Event
		err    error
	}
	waiting := make(chan struct{})
	var waitOnce sync.Once
	idleDeliveryWaitHook = func() { waitOnce.Do(func() { close(waiting) }) }
	t.Cleanup(func() { idleDeliveryWaitHook = nil })
	run := make(chan started, 1)
	go func() {
		events, err := loop.Run(context.Background(), "USER_PROMPT")
		run <- started{events, err}
	}()
	var got started
	select {
	case got = <-run: // returned while the delivery still owns the conversation
		close(writer.release)
	case <-waiting:
		close(writer.release)
		got = <-run
	}
	if got.err != nil {
		t.Fatalf("user message refused during idle report delivery: %v", got.err)
	}
	for event := range got.events {
		if e, ok := event.(ErrorEvent); ok {
			t.Fatal(e.Err)
		}
	}
	<-delivered

	report, prompt := -1, -1
	writer.mu.Lock()
	for i, m := range writer.messages {
		if strings.Contains(m.Content, "IDLE_REPORT") {
			report = i
		}
		if m.Content == "USER_PROMPT" {
			prompt = i
		}
	}
	writer.mu.Unlock()
	if report < 0 || prompt < 0 || report > prompt {
		t.Fatalf("report=%d prompt=%d: the report must be saved before the user's message", report, prompt)
	}
}

// A real run still refuses a second Run at once.
func TestRunStillRefusedWhileARunOwnsTheConversation(t *testing.T) {
	loop, err := NewLoop(LoopConfig{Provider: makeScriptedProvider("unused"), Registry: tools.NewRegistry(), Writer: &recordingWriter{}})
	if err != nil {
		t.Fatal(err)
	}
	if !loop.sessionBusy.CompareAndSwap(false, true) {
		t.Fatal("conversation already owned")
	}
	defer loop.releaseConversation()
	if _, err := loop.Run(context.Background(), "second"); err == nil || !strings.Contains(err.Error(), "still finishing") {
		t.Fatalf("Run during a run: %v", err)
	}
}
