package webgui

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Audit: a worker report of a conversation in project A woke nothing while
// the user had project B open; the reports waited until they came back. The
// automatic turn now runs in the conversation's own workspace.
func TestGUIWakeRunsInItsOwnProjectWhileAnotherIsOpen(t *testing.T) {
	srv := newTestServer(t, false)
	projA, projB := t.TempDir(), t.TempDir()
	srv.eng.setHome(projA)
	if err := os.WriteFile(filepath.Join(srv.eng.DataDir(), "config.toml"), []byte("orchestrator = true\npreflight_repo = false\nbackground_wake_debounce_ms = 30\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider := &wakeGUIProvider{release: make(chan struct{}), woke: make(chan struct{})}
	srv.eng.mu.Lock()
	srv.eng.prov = provider
	srv.eng.mu.Unlock()
	defer func() {
		select {
		case <-provider.release:
		default:
			close(provider.release)
		}
	}()
	sid := ""
	if err := srv.eng.runStream(context.Background(), "Delegate a background review.", "", "", func(ev wireEvent) {
		if ev.Type == "session" {
			sid = ev.SessionID
		}
	}); err != nil {
		t.Fatal(err)
	}
	for wait := time.Now().Add(5 * time.Second); provider.workerCalls.Load() == 0 && time.Now().Before(wait); {
		time.Sleep(10 * time.Millisecond)
	}
	if sid == "" || provider.workerCalls.Load() == 0 {
		t.Fatalf("sid=%q worker calls=%d", sid, provider.workerCalls.Load())
	}
	// The user opens project B; then project A's worker reports.
	srv.eng.setHome(projB)
	sub, _, unsubscribe := srv.eng.syncHub.subscribe(sid, "observer")
	defer unsubscribe()
	close(provider.release)
	waitCompletionTest(t, provider.woke, "automatic turn of project A while B is open")
	deadline := time.After(15 * time.Second)
	for finished := false; !finished; {
		select {
		case frame := <-sub.events:
			finished = frame.Type == "run_finished" && frame.SessionID == sid
		case <-deadline:
			t.Fatal("the automatic turn did not finish")
		}
	}
	provider.mu.Lock()
	wakeErr := provider.wakeErr
	provider.mu.Unlock()
	if wakeErr != nil {
		t.Fatal(wakeErr)
	}
	if got := srv.eng.Home(); got != projB {
		t.Fatalf("the automatic turn switched the open project to %q", got)
	}
}
