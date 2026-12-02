package session

import (
	"context"
	"database/sql"
	"time"

	"supercli/internal/system/cmdhistory"
)

// toolTimingsSchema: one row per finished tool call (cmdhistory.Record).
// No foreign key to sessions: deleting a conversation must not erase how
// long "zig build" usually takes. Rows older than toolTimingsRetention are
// pruned when the store opens.
var toolTimingsSchema = []string{
	`CREATE TABLE IF NOT EXISTS tool_call_timings (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		session_id   TEXT NOT NULL DEFAULT '',
		worker_id    TEXT NOT NULL DEFAULT '',
		tool         TEXT NOT NULL,
		kind         TEXT NOT NULL DEFAULT '',
		pattern      TEXT NOT NULL DEFAULT '',
		started_at   INTEGER NOT NULL,
		ended_at     INTEGER NOT NULL,
		duration_ms  INTEGER NOT NULL,
		status       TEXT NOT NULL,
		exit_code    INTEGER,
		max_quiet_ms INTEGER NOT NULL DEFAULT 0,
		background   INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_tool_call_timings_pattern ON tool_call_timings(tool, pattern, ended_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_tool_call_timings_ended ON tool_call_timings(ended_at)`,
}

const toolTimingsRetention = 180 * 24 * time.Hour

func (s *Store) migrateToolTimings() error {
	for _, q := range toolTimingsSchema {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`DELETE FROM tool_call_timings WHERE ended_at < ?`, time.Now().Add(-toolTimingsRetention).UnixMilli())
	return err
}

// InsertToolTimings appends finished tool calls in one transaction.
func (s *Store) InsertToolTimings(ctx context.Context, records []cmdhistory.Record) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO tool_call_timings
		(session_id, worker_id, tool, kind, pattern, started_at, ended_at, duration_ms, status, exit_code, max_quiet_ms, background)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, r := range records {
		var exit sql.NullInt64
		if r.ExitCode != nil {
			exit = sql.NullInt64{Int64: int64(*r.ExitCode), Valid: true}
		}
		bg := 0
		if r.Background {
			bg = 1
		}
		if _, err := stmt.ExecContext(ctx, r.SessionID, r.WorkerID, r.Tool, r.Kind, r.Pattern,
			r.Started.UnixMilli(), r.Ended.UnixMilli(), r.Duration().Milliseconds(), r.Status, exit,
			r.MaxQuiet.Milliseconds(), bg); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// ToolTimingSamples returns up to limit most recent complete runs (ok or
// failed with an exit) of one tool pattern, newest first.
func (s *Store) ToolTimingSamples(ctx context.Context, tool, pattern string, limit int) ([]cmdhistory.Sample, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT duration_ms, max_quiet_ms FROM tool_call_timings
		WHERE tool = ? AND pattern = ? AND status IN (?, ?)
		ORDER BY ended_at DESC LIMIT ?`, tool, pattern, cmdhistory.StatusOK, cmdhistory.StatusFailed, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cmdhistory.Sample
	for rows.Next() {
		var d, q int64
		if err := rows.Scan(&d, &q); err != nil {
			return nil, err
		}
		out = append(out, cmdhistory.Sample{Duration: time.Duration(d) * time.Millisecond, MaxQuiet: time.Duration(q) * time.Millisecond})
	}
	return out, rows.Err()
}
