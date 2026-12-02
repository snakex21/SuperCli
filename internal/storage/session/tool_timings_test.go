package session

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"supercli/internal/system/cmdhistory"
)

// An existing database without the table gains it on open, and records
// round-trip into per-pattern samples (complete runs only).
func TestToolTimingsMigrationAndSamples(t *testing.T) {
	dir := t.TempDir()
	// A pre-existing sessions.db from an older version (no timings table).
	old, err := sql.Open("sqlite", filepath.Join(dir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE sessions (id TEXT PRIMARY KEY, cwd TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', model TEXT NOT NULL, parent_id TEXT, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, message_count INTEGER NOT NULL DEFAULT 0, token_in INTEGER NOT NULL DEFAULT 0, token_out INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	exit := 0
	var recs []cmdhistory.Record
	for i := 1; i <= 3; i++ {
		recs = append(recs, cmdhistory.Record{Tool: "ctx_execute", Pattern: "zig build", Started: base, Ended: base.Add(time.Duration(i) * time.Minute), Status: cmdhistory.StatusOK, ExitCode: &exit, MaxQuiet: time.Duration(i) * time.Second})
	}
	recs = append(recs, cmdhistory.Record{Tool: "ctx_execute", Pattern: "zig build", Started: base, Ended: base.Add(15 * time.Minute), Status: cmdhistory.StatusTimeout})
	if err := s.InsertToolTimings(ctx, recs); err != nil {
		t.Fatal(err)
	}
	samples, err := s.ToolTimingSamples(ctx, "ctx_execute", "zig build", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 3 {
		t.Fatalf("timeout runs must not count: %d samples", len(samples))
	}
	st := cmdhistory.Summarize(samples)
	if st.Median != 2*time.Minute || st.QuietP90 != 3*time.Second {
		t.Fatalf("stats %+v", st)
	}
	// Reopening is idempotent.
	s.Close()
	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
}
