package housekeeping

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"supercli/internal/maintenance"
	"supercli/internal/storage/session"
	"supercli/internal/system/config"
)

func TestIdlePassAndRunningSession(t *testing.T) {
	s, err := session.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := filepath.Join(s.Root(), ".supercli", "snapshots")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "screen-1.png")
	if err := os.WriteFile(path, []byte("snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-90 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	c := config.HousekeepingConfig{}.Defaults()
	end, err := maintenance.BeginPortableRun(context.Background(), s.Root())
	if err != nil {
		t.Fatal(err)
	}
	maintenance.WhilePortableIdle(context.Background(), s.Root(), func(ctx context.Context) { t.Fatal("housekeeping entered a running chat") })
	if _, err := os.Stat(path); err != nil {
		t.Fatal("running chat lost snapshot")
	}
	end()
	ran := maintenance.WhilePortableIdle(context.Background(), s.Root(), func(ctx context.Context) {
		if err := Run(ctx, s, c, time.Now()); err != nil {
			t.Fatal(err)
		}
	})
	if !ran {
		t.Fatal("idle pass skipped")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unreferenced old snapshot not pruned: %v", err)
	}
}

func TestStartDoesNotRunMaintenanceSynchronously(t *testing.T) {
	s, err := session.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	Start(s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), ".housekeeping.lock")); !os.IsNotExist(err) {
		t.Fatalf("startup performed maintenance: %v", err)
	}
}

// A pass runs at most once a day across restarts, only after the app has
// been idle, and an unfinished pass is retried at most hourly (idle-CPU
// audit: every launch walked all checkpoints ~80 s after start).
func TestHousekeepingPassIsDailyAndIdleOnly(t *testing.T) {
	store, err := session.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	defer func(old time.Duration) { idleBeforePass = old }(idleBeforePass)
	idleBeforePass = 200 * time.Millisecond
	end := maintenance.BeginRun() // a chat runs
	if due(ctx, store, time.Now()) {
		t.Fatal("a pass during a chat")
	}
	end()
	if due(ctx, store, time.Now()) {
		t.Fatal("a pass right after a chat")
	}
	time.Sleep(250 * time.Millisecond)
	if !due(ctx, store, time.Now()) {
		t.Fatal("no pass after the idle time")
	}
}

func TestHousekeepingStampsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := session.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	defer func(old time.Time) { processStartedAt = old }(processStartedAt)
	processStartedAt = now.Add(-time.Hour)
	defer func(old time.Duration) { idleBeforePass = old }(idleBeforePass)
	idleBeforePass = 0 // idleness is covered above
	_ = store.SetHousekeepingStamp(ctx, stampAttempted, now.Add(-2*time.Hour))
	_ = store.SetHousekeepingStamp(ctx, stampCompleted, now.Add(-2*time.Hour))
	store.Close()
	store, err = session.OpenStore(dir) // the app restarted
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if due(ctx, store, now) {
		t.Fatal("a second pass the same day after a restart")
	}
	_ = store.SetHousekeepingStamp(ctx, stampCompleted, now.Add(-25*time.Hour))
	_ = store.SetHousekeepingStamp(ctx, stampAttempted, now.Add(-30*time.Minute))
	if due(ctx, store, now) {
		t.Fatal("an unfinished pass retried within the hour")
	}
	_ = store.SetHousekeepingStamp(ctx, stampAttempted, now.Add(-2*time.Hour))
	if !due(ctx, store, now) {
		t.Fatal("no pass a day later")
	}
}
