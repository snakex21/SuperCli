package session

import (
	"fmt"
	"testing"
)

func TestHumanToolDetailsDoNotEvictModelOutputs(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.Create("fixture", "fixture", "separate UI budget")
	if err != nil {
		t.Fatal(err)
	}
	defer func(n int) { maxWorkerDetailsPerSession = n }(maxWorkerDetailsPerSession)
	maxWorkerDetailsPerSession = 300
	writer := NewWriter(store, sess.ID)
	if err = writer.SaveToolOutput(t.Context(), "out_model", "model evidence"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= maxWorkerDetailsPerSession; i++ {
		if err = writer.SaveToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", i), "human detail"); err != nil {
			t.Fatal(err)
		}
	}
	if text, err := writer.ReadToolOutput(t.Context(), "out_model"); err != nil || text != "model evidence" {
		t.Fatal("UI cache evicted model evidence")
	}
	// More than the old global 256: an old row's details still open.
	if _, err = writer.ReadToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", 1)); err != nil {
		t.Fatal("worker details were evicted below the per-conversation budget")
	}
	if _, err = writer.ReadToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", 0)); err == nil {
		t.Fatal("UI cache is unbounded")
	}
	for i := 0; i < maxSavedOutputs; i++ {
		if err = writer.SaveToolOutput(t.Context(), fmt.Sprintf("out_model_%d", i), "model evidence"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = writer.ReadToolOutput(t.Context(), "out_model"); err == nil {
		t.Fatal("model cache is unbounded")
	}
	if _, err = writer.ReadToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", maxWorkerDetailsPerSession)); err != nil {
		t.Fatal("model cache evicted human detail")
	}
}

// Over the global budget the least recently written conversation loses its
// worker details first; the conversation being written never does.
func TestWorkerDetailsEvictLeastRecentConversation(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	defer func(n int64) { maxWorkerDetailBytesTotal = n }(maxWorkerDetailBytesTotal)
	maxWorkerDetailBytesTotal = 350
	var writers []*Writer
	for i := 0; i < 3; i++ {
		sess, err := store.Create("fixture", "fixture", fmt.Sprintf("s%d", i))
		if err != nil {
			t.Fatal(err)
		}
		writers = append(writers, NewWriter(store, sess.ID))
	}
	save := func(w *Writer, n int) {
		if err := w.SaveToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", n), string(make([]byte, 100))); err != nil {
			t.Fatal(err)
		}
	}
	save(writers[0], 1)
	save(writers[1], 2)
	save(writers[0], 3) // conversation 0 is now the more recent one (200 bytes)
	save(writers[2], 4) // 400 bytes: conversation 1 is the least recent
	if _, err := writers[0].ReadToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", 2)); err == nil {
		t.Fatal("least recently used conversation kept its details over the budget")
	}
	for _, n := range []int{3, 4} {
		if _, err := writers[0].ReadToolOutput(t.Context(), fmt.Sprintf("worker_ui_%032x", n)); err != nil {
			t.Fatalf("detail %d evicted: %v", n, err)
		}
	}
}

func TestWorkerLiveActivityReplacedAndDeleted(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.Create("fixture", "fixture", "live journal")
	if err != nil {
		t.Fatal(err)
	}
	w := NewWriter(store, sess.ID)
	for _, text := range []string{`{"v":1}`, `{"v":2}`} {
		if err := w.SaveWorkerLiveActivity(t.Context(), "worker-1", []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := store.LoadWorkerLiveActivity(t.Context(), sess.ID, "worker-1"); string(got) != `{"v":2}` {
		t.Fatalf("live journal = %q", got)
	}
	if got, _ := store.LoadWorkerLiveActivity(t.Context(), "other", "worker-1"); got != nil {
		t.Fatal("another conversation read the journal")
	}
	if err := w.DeleteWorkerLiveActivity(t.Context(), "worker-1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.LoadWorkerLiveActivity(t.Context(), sess.ID, "worker-1"); got != nil {
		t.Fatal("journal kept after the report")
	}
}
