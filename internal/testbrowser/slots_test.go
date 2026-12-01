package testbrowser

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// A slot held by one acquirer (here: this process) makes the next wait until
// it is released; the wait does not consume the caller's deadline.
func TestSlotWaitsAndDoesNotUseTheDeadline(t *testing.T) {
	t.Setenv("SUPERCLI_TEST_BROWSERS", "1")
	t.Setenv("SUPERCLI_TEST_BROWSER_SLOTS", t.TempDir()) // a private pool for this test
	first, _, err := acquireSlot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	got := make(chan time.Duration, 1)
	go func() {
		s, waited, err := acquireSlot(ctx) // a deadline alone does not stop the wait
		if err == nil {
			s.release()
		}
		got <- waited
	}()
	time.Sleep(400 * time.Millisecond) // past the caller's deadline
	first.release()
	waited := <-got
	if waited < 300*time.Millisecond {
		t.Fatalf("the second acquirer did not wait for the slot: %v", waited)
	}
	moved, done := shifted(ctx, waited)
	defer done()
	if moved.Err() != nil {
		t.Fatal("the deadline was not moved by the time spent waiting")
	}
	// An explicit cancellation still ends the shifted context.
	parent, stop := context.WithCancel(context.Background())
	child, end := shifted(parent, time.Second)
	defer end()
	stop()
	select {
	case <-child.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not reach the shifted context")
	}
}

// A test process that dies while holding a slot does not leave it taken:
// the operating system releases its file lock.
func TestSlotOfACrashedHolderIsFree(t *testing.T) {
	if os.Getenv("SLOT_CHILD") == "1" {
		if _, _, err := acquireSlot(context.Background()); err != nil {
			os.Exit(3)
		}
		os.Exit(0) // "crash": exits holding the slot, no release
	}
	t.Setenv("SUPERCLI_TEST_BROWSERS", "1")
	t.Setenv("SUPERCLI_TEST_BROWSER_SLOTS", t.TempDir())
	cmd := exec.Command(os.Args[0], "-test.run=^TestSlotOfACrashedHolderIsFree$")
	cmd.Env = append(os.Environ(), "SLOT_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v %s", err, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		s, _, err := acquireSlot(ctx)
		if err == nil {
			s.release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("the slot of an exited holder stayed taken")
	}
}
