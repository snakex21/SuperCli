package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"supercli/internal/storage/session"
)

// The session writer is the store a worker's loop really has.
var _ workerLiveActivityStore = (*session.Writer)(nil)
var _ SavedLiveActivityLoader = (*session.Store)(nil)

type fakeLiveStore struct {
	saved   map[string][]byte
	deletes int
}

func (f *fakeLiveStore) SaveToolOutput(context.Context, string, string) error { return nil }
func (f *fakeLiveStore) ReadToolOutput(context.Context, string) (string, error) {
	return "", fmt.Errorf("none")
}
func (f *fakeLiveStore) SaveWorkerLiveActivity(_ context.Context, id string, data []byte) error {
	f.saved[id] = append([]byte(nil), data...)
	return nil
}
func (f *fakeLiveStore) DeleteWorkerLiveActivity(_ context.Context, id string) error {
	f.deletes++
	delete(f.saved, id)
	return nil
}
func (f *fakeLiveStore) LoadWorkerLiveActivity(_ context.Context, _, id string) ([]byte, error) {
	return f.saved[id], nil
}

func TestWorkerLiveJournalSavedDuringRunAndDroppedAfterReport(t *testing.T) {
	defer func(d time.Duration) { workerLiveSaveEvery = d }(workerLiveSaveEvery)
	workerLiveSaveEvery = time.Millisecond
	store := &fakeLiveStore{saved: map[string][]byte{}}
	w := &Worker{ID: "worker-7", Loop: &Loop{toolOutputs: store}}
	ui := &workerUIActivity{Version: 1, ID: w.ID, Run: 1, Calls: []workerUIToolCall{}}
	s := newWorkerLiveSaver(w, ui)
	if s == nil {
		t.Fatal("no saver for a store that keeps live journals")
	}
	for i := 0; i < 3; i++ {
		ui.call(ToolCallEvent{ID: fmt.Sprint(i), Name: "ctx_execute", Args: `{"command":["zig","build"]}`})
		s.note(time.Now().Add(time.Duration(i+1) * time.Second))
	}
	got := SavedWorkerActivity(context.Background(), store, "s", w.ID)
	var decoded workerUIActivity
	if json.Unmarshal(got, &decoded) != nil || len(decoded.Calls) != 3 {
		t.Fatalf("saved journal = %s", got)
	}
	if SavedWorkerActivity(context.Background(), store, "s", "worker-8") != nil {
		t.Fatal("journal served for another worker")
	}
	s.finish(WorkerStatusInterrupted)
	if store.deletes != 0 {
		t.Fatal("an interrupted run lost its journal")
	}
	s.finish("done")
	if store.deletes != 1 || len(store.saved) != 0 {
		t.Fatal("a reported run kept its live journal")
	}
}

// A long run (thousands of build calls) keeps 2000 rows and encodes quickly.
func TestWorkerUIJournalKeepsLongRuns(t *testing.T) {
	a := workerUIActivity{Version: 1, ID: "worker-1", Run: 1}
	for i := 0; i < 2400; i++ {
		id := fmt.Sprint(i)
		a.call(ToolCallEvent{ID: id, Name: "ctx_execute", Args: strings.Repeat("x", 900)})
		a.result(ToolResultEvent{ID: id, Output: strings.Repeat("build output\n", 50)})
	}
	start := time.Now()
	raw := a.encode()
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("encode took %v", took)
	}
	var decoded workerUIActivity
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Calls) < 1000 || len(raw) > workerUIByteLimit || decoded.Omitted != 2400-len(decoded.Calls) {
		t.Fatalf("kept %d calls (%d bytes), omitted %d", len(decoded.Calls), len(raw), decoded.Omitted)
	}
	if decoded.Calls[len(decoded.Calls)-1].ID != "2399" {
		t.Fatal("newest call lost")
	}
}
