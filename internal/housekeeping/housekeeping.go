package housekeeping

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"sync"
	"time"

	"supercli/internal/checkpoint"
	"supercli/internal/maintenance"
	"supercli/internal/storage/session"
	"supercli/internal/system/config"
)

// Scheduling (idle-CPU audit: every launch walked all checkpoint stores and
// scanned the 700 MB session database ~80 s after start, at 8% CPU and
// 20 MB/s disk while the user did nothing). A pass now runs at most once a
// day across restarts (the time is saved in housekeeping_meta), only after
// the app has been idle (no chat or worker run) for idleBeforePass, never
// in the first startupGrace, and an unfinished pass is retried at most
// hourly. A chat or worker run still cancels a pass at once.
var (
	startupGrace     = 10 * time.Minute
	checkEvery       = 5 * time.Minute
	idleBeforePass   = 10 * time.Minute
	passInterval     = 24 * time.Hour
	retryInterval    = time.Hour
	processStartedAt = time.Now()
)

const (
	stampCompleted = "housekeeping_completed"
	stampAttempted = "housekeeping_attempted"
)

// due reports whether a pass may start now.
func due(ctx context.Context, s *session.Store, now time.Time) bool {
	if maintenance.IdleFor(processStartedAt) < idleBeforePass {
		return false
	}
	completed, err := s.HousekeepingStamp(ctx, stampCompleted)
	if err != nil || now.Sub(completed) < passInterval {
		return false
	}
	attempted, err := s.HousekeepingStamp(ctx, stampAttempted)
	return err == nil && now.Sub(attempted) >= retryInterval
}

// Start only a timer at open: no census, Git, hashing or VACUUM on startup.
// The store owns the task and cancels/joins it before closing SQLite.
func Start(s *session.Store) {
	s.StartBackgroundTask(func(ctx context.Context) {
		timer := time.NewTimer(startupGrace)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			timer.Reset(checkEvery)
			if !due(ctx, s, time.Now()) {
				continue
			}
			_ = s.SetHousekeepingStamp(ctx, stampAttempted, time.Now())
			maintenance.WhilePortableIdle(ctx, s.Root(), func(idle context.Context) {
				bounded, stop := context.WithTimeout(idle, 2*time.Minute)
				defer stop()
				tc, err := config.LoadToml(filepath.Join(s.Root(), "config.toml"))
				if err != nil {
					log.Printf("housekeeping: config: %v", err)
					return
				}
				c := tc.Housekeeping.Defaults()
				if c.Enabled != nil && !*c.Enabled {
					return
				}
				// Low CPU and disk priority for the whole pass.
				defer maintenance.Background()()
				if err := Run(bounded, s, c, time.Now()); err != nil {
					if !errors.Is(err, context.Canceled) {
						log.Printf("housekeeping: %v", err)
					}
					return
				}
				_ = s.SetHousekeepingStamp(ctx, stampCompleted, time.Now())
			})
		}
	})
}

// Run executes one conservative pass, only while the caller owns idle priority.
func Run(ctx context.Context, s *session.Store, c config.HousekeepingConfig, now time.Time) error {
	gate, err := checkpoint.NewStoreGate(s.Root())
	if err != nil {
		return err
	}
	lease, err := gate.TryAcquire(ctx)
	if errors.Is(err, checkpoint.ErrStoreBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lease.Close()
	// A complete ID census is mandatory; never infer orphanhood from a failed
	// lookup or a paginated list. StoreGate also serializes session deletion.
	sessions, err := s.SessionIDs(ctx)
	if err != nil {
		return err
	}
	if c.CheckpointKeepPerSession >= 0 && c.CheckpointMaxAgeDays > 0 {
		if _, err := checkpoint.PruneSessionsLocked(ctx, s.Root(), sessions, nil, checkpoint.SessionRetention{KeepPerSession: c.CheckpointKeepPerSession, MaxAge: days(c.CheckpointMaxAgeDays)}, now); err != nil {
			return err
		}
	}
	if c.SnapshotMaxAgeDays > 0 && c.SnapshotMaxBytes >= 0 {
		if _, err := s.PruneSnapshotFiles(ctx, c, now); err != nil {
			return err
		}
	}
	// Worker snapshots by handle and finished-worker history prune; the first
	// pass migrates existing rows after a backup copy (session/slim.go).
	if rep, err := s.Slim(ctx, session.DefaultSlimPolicy, now); err != nil {
		log.Printf("housekeeping: slim: %v", err)
	} else if rep.ActivityRows > 0 || rep.PrunedWorkers > 0 {
		log.Printf("housekeeping: slim: backup=%q snapshots=%d workers=%d size %d -> %d bytes in %s",
			rep.Backup, rep.ActivityRows, rep.PrunedWorkers, rep.BytesBefore, rep.BytesAfter, rep.Elapsed.Round(time.Millisecond))
	}
	if c.WorkdirCleanupOn() {
		runWorkdirCleanup(ctx, s, c, now)
	}
	_, err = s.VacuumIfNeeded(ctx, c, now)
	return err
}

// workdirBusy is the process's worker/chat check, registered by the GUI
// engine (workers in "created" state have no run yet). Nil = idle gate only.
var (
	workdirBusyMu sync.Mutex
	workdirBusy   func() bool
)

// SetWorkdirBusy registers the check that keeps the automatic work-folder
// cleanup away from running or created workers and active chats.
func SetWorkdirBusy(fn func() bool) {
	workdirBusyMu.Lock()
	workdirBusy = fn
	workdirBusyMu.Unlock()
}

// WorkdirBusyNow reports a foreground run in this process or the registered
// worker check.
func WorkdirBusyNow() bool {
	if maintenance.IdleFor(processStartedAt) == 0 {
		return true
	}
	workdirBusyMu.Lock()
	fn := workdirBusy
	workdirBusyMu.Unlock()
	return fn != nil && fn()
}

// runWorkdirCleanup is the opt-in automatic part (workdir_cleanup = true).
// Errors are logged; the rest of the pass continues.
func runWorkdirCleanup(ctx context.Context, s *session.Store, c config.HousekeepingConfig, now time.Time) {
	maxAge, ok := WorkdirMaxAge(c.WorkdirMaxAgeDays)
	if !ok {
		return
	}
	projects, err := s.HistoryWorkspaces(ctx)
	if err != nil {
		log.Printf("housekeeping: workdirs: %v", err)
		return
	}
	rep, err := CleanWorkdirs(ctx, WorkdirRoots(s.Root(), projects), now, maxAge, WorkdirBusyNow)
	if err != nil && !errors.Is(err, ErrWorkdirBusy) && !errors.Is(err, context.Canceled) {
		log.Printf("housekeeping: workdirs: %v", err)
	}
	if rep.Removed > 0 || len(rep.Errors) > 0 {
		log.Printf("housekeeping: workdirs: removed %d folders, freed %d bytes, %d errors", rep.Removed, rep.FreedBytes, len(rep.Errors))
	}
}

// Clamp untrusted config before duration multiplication.
func days(n int) time.Duration {
	if n > 36500 {
		n = 36500
	}
	return time.Duration(n) * 24 * time.Hour
}
