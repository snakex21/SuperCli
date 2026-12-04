package session

import (
	"context"
	"testing"
)

// Each counting window keeps its own counts: an automatic stop or an
// interruption resume counted in another window never resets the daily cap
// of failed-worker resumes (1.0.49 kept one window, so alternating kinds
// started every count from zero again).
func TestAutoResumeWindowsCountIndependently(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.Create("fixture", "fixture", "windows")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	take := func(window string, limit int) (int, bool) {
		t.Helper()
		n, ok, err := store.TakeAutoResume(ctx, sess.ID, "worker-612", window, limit)
		if err != nil {
			t.Fatal(err)
		}
		return n, ok
	}
	if n, ok := take("failed:2026-12-04", 2); !ok || n != 1 {
		t.Fatalf("first: %d %v", n, ok)
	}
	if n, ok := take("stop:2026-12-04", 1); !ok || n != 1 {
		t.Fatalf("stop window: %d %v", n, ok)
	}
	if n, ok := take("failed:2026-12-04", 2); !ok || n != 2 {
		t.Fatalf("second failed resume after a stop: %d %v (the stop reset the count)", n, ok)
	}
	if n, ok := take("failed:2026-12-04", 2); ok || n != 2 {
		t.Fatalf("third failed resume: %d %v, want refused at 2", n, ok)
	}
	if n, err := store.PeekAutoResume(ctx, sess.ID, "worker-612", "failed:2026-12-04"); err != nil || n != 2 {
		t.Fatalf("peek: %d %v", n, err)
	}
	if n, _ := store.PeekAutoResume(ctx, sess.ID, "worker-612", "failed:2026-12-05"); n != 0 {
		t.Fatalf("another day: %d", n)
	}
	// Old windows are dropped, so the state stays small.
	for i := 0; i < autoResumeWindows+5; i++ {
		take("loop:mark-"+string(rune('a'+i)), 2)
	}
	st, err := store.loadAutoResume(ctx, store.db, sess.ID)
	if err != nil || len(st.Windows) > autoResumeWindows || len(st.Order) != len(st.Windows) {
		t.Fatalf("windows kept: %d (order %d) %v", len(st.Windows), len(st.Order), err)
	}
}
