// Package session persists agent conversations to SQLite and
// reconstructs them on resume. F2.c covers sessions + messages;
// checkpointing lands in F2.d.
package session

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id            TEXT PRIMARY KEY,
			cwd           TEXT NOT NULL,
			title         TEXT NOT NULL DEFAULT '',
			model         TEXT NOT NULL,
			provider      TEXT NOT NULL DEFAULT '',
			reasoning_effort TEXT NOT NULL DEFAULT '',
			parent_id     TEXT,
			created_at    INTEGER NOT NULL,
			updated_at    INTEGER NOT NULL,
			message_count INTEGER NOT NULL DEFAULT 0,
			token_in      INTEGER NOT NULL DEFAULT 0,
			token_out     INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY (parent_id) REFERENCES sessions(id) ON DELETE SET NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_list ON sessions(updated_at DESC, created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_cwd_list ON sessions(cwd, updated_at DESC, created_at DESC, id DESC)`,
		// The composite indexes subsume the old single-column indexes. Dropping
		// them avoids paying for four index updates on every appended message.
		`DROP INDEX IF EXISTS idx_sessions_updated`,
		`DROP INDEX IF EXISTS idx_sessions_cwd`,
		`CREATE TABLE IF NOT EXISTS prompt_queue (
			id         TEXT PRIMARY KEY,
			cwd        TEXT NOT NULL,
			session_id TEXT,
			prompt     TEXT NOT NULL,
			position   INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE SET NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_prompt_queue_cwd ON prompt_queue(cwd, position)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id              INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id      TEXT NOT NULL,
			seq             INTEGER NOT NULL,
			role            TEXT NOT NULL,
			content         TEXT,
			parts_json      TEXT,
			tool_call_id    TEXT,
			tool_calls_json TEXT,
			name            TEXT,
			origin_json     TEXT NOT NULL DEFAULT '',
			created_at      INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
			UNIQUE (session_id, seq)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, seq)`,
		// User edits of assistant replies. The exact original row payload is
		// kept for a lossless restore; messages always holds the model's view.
		`CREATE TABLE IF NOT EXISTS message_edits (
			message_id          INTEGER PRIMARY KEY,
			session_id          TEXT NOT NULL,
			original_content    TEXT NOT NULL DEFAULT '',
			original_parts_json TEXT NOT NULL DEFAULT '',
			edited_content      TEXT NOT NULL DEFAULT '',
			edited_parts_json   TEXT NOT NULL DEFAULT '',
			model_visible       INTEGER NOT NULL DEFAULT 0,
			updated_at          INTEGER NOT NULL,
			FOREIGN KEY (message_id) REFERENCES messages(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_message_edits_session ON message_edits(session_id)`,
		`CREATE TABLE IF NOT EXISTS message_attachments (
			session_id TEXT NOT NULL,
			user_seq   INTEGER NOT NULL,
			paths_json TEXT NOT NULL DEFAULT '[]',
			created_at INTEGER NOT NULL,
			PRIMARY KEY (session_id, user_seq),
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS tool_outputs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			handle TEXT NOT NULL UNIQUE,
			session_id TEXT NOT NULL,
			content BLOB NOT NULL,
			bytes INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tool_outputs_session ON tool_outputs(session_id)`,
		`CREATE TABLE IF NOT EXISTS session_tool_discovery (
			session_id TEXT PRIMARY KEY,
			names_json BLOB NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS session_workers (
			session_id TEXT NOT NULL,
			worker_id TEXT NOT NULL,
			agent TEXT NOT NULL,
			description TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '',
			base_dir TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			runs INTEGER NOT NULL DEFAULT 0,
			messages_json BLOB NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (session_id, worker_id),
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS session_context_models (
			session_id TEXT PRIMARY KEY,
			provider TEXT NOT NULL,
			model TEXT NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS session_context_projections (
			session_id    TEXT PRIMARY KEY,
			through_seq   INTEGER NOT NULL,
			messages_json BLOB NOT NULL,
			updated_at    INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS session_usage (
			id                    INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id            TEXT NOT NULL,
			call_seq              INTEGER NOT NULL,
			provider              TEXT NOT NULL DEFAULT '',
			provider_type         TEXT NOT NULL DEFAULT '',
			endpoint_host         TEXT NOT NULL DEFAULT '',
			model                 TEXT NOT NULL DEFAULT '',
			input_tokens          INTEGER NOT NULL DEFAULT 0,
			output_tokens         INTEGER NOT NULL DEFAULT 0,
			cached_input_tokens   INTEGER NOT NULL DEFAULT 0,
			reasoning_tokens      INTEGER NOT NULL DEFAULT 0,
			has_cached_input      INTEGER NOT NULL DEFAULT 0,
			has_reasoning         INTEGER NOT NULL DEFAULT 0,
			ttft_ms               INTEGER NOT NULL DEFAULT 0,
			duration_ms           INTEGER NOT NULL DEFAULT 0,
			has_timing            INTEGER NOT NULL DEFAULT 0,
			prefill_evaluated_tokens INTEGER NOT NULL DEFAULT 0,
			prefill_tokens_per_second REAL NOT NULL DEFAULT 0,
			prefill_budget_tokens INTEGER NOT NULL DEFAULT 0,
			prefill_budget_source TEXT NOT NULL DEFAULT '',
			context_window        INTEGER NOT NULL DEFAULT 0,
			ctx_system_tokens     INTEGER NOT NULL DEFAULT 0,
			ctx_user_tokens       INTEGER NOT NULL DEFAULT 0,
			ctx_assistant_tokens  INTEGER NOT NULL DEFAULT 0,
			ctx_tool_tokens       INTEGER NOT NULL DEFAULT 0,
			ctx_other_tokens      INTEGER NOT NULL DEFAULT 0,
			request_trace_json    TEXT NOT NULL DEFAULT '',
			source                TEXT NOT NULL DEFAULT 'model',
			created_at            INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
			UNIQUE (session_id, call_seq)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_session_usage_session ON session_usage(session_id, call_seq)`,
		`CREATE INDEX IF NOT EXISTS idx_session_usage_created ON session_usage(created_at)`,
		`CREATE TABLE IF NOT EXISTS session_turns (
			id                    INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id            TEXT NOT NULL,
			assistant_seq         INTEGER NOT NULL,
			duration_ms           INTEGER NOT NULL DEFAULT 0,
			input_tokens          INTEGER NOT NULL DEFAULT 0,
			output_tokens         INTEGER NOT NULL DEFAULT 0,
			cached_input_tokens   INTEGER NOT NULL DEFAULT 0,
			reasoning_tokens      INTEGER NOT NULL DEFAULT 0,
			has_cached_input      INTEGER NOT NULL DEFAULT 0,
			has_reasoning         INTEGER NOT NULL DEFAULT 0,
			tool_calls            INTEGER NOT NULL DEFAULT 0,
			tool_failures         INTEGER NOT NULL DEFAULT 0,
			steps                 INTEGER NOT NULL DEFAULT 0,
			model_calls           INTEGER NOT NULL DEFAULT 0,
			failed_model_calls    INTEGER NOT NULL DEFAULT 0,
			canceled_model_calls  INTEGER NOT NULL DEFAULT 0,
			background_calls      INTEGER NOT NULL DEFAULT 0,
			helper_calls          INTEGER NOT NULL DEFAULT 0,
			aux_calls             INTEGER NOT NULL DEFAULT 0,
			aux_us                INTEGER NOT NULL DEFAULT 0,
			phases_json           TEXT NOT NULL DEFAULT '{}',
			file_changes_json     TEXT NOT NULL DEFAULT '[]',
			created_at            INTEGER NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
			UNIQUE (session_id, assistant_seq)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_session_turns_session ON session_turns(session_id, assistant_seq)`,
		`CREATE INDEX IF NOT EXISTS idx_session_turns_created ON session_turns(created_at)`,
	}
	stmts = append(stmts, billingSchemaStatements...)
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("exec %q: %w", firstLine(q), err)
		}
	}
	// Legacy rows retain unknown provenance; never infer authorship from role.
	if err := s.ensureTableColumn("messages", "origin_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, column := range []struct {
		name string
		def  string
	}{
		{"provider", "TEXT NOT NULL DEFAULT ''"},
		{"reasoning_effort", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureSessionColumn(column.name, column.def); err != nil {
			return err
		}
	}
	for _, column := range []struct {
		name string
		def  string
	}{
		{"ttft_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"duration_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"has_timing", "INTEGER NOT NULL DEFAULT 0"},
		{"prefill_evaluated_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"prefill_tokens_per_second", "REAL NOT NULL DEFAULT 0"},
		{"prefill_budget_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"prefill_budget_source", "TEXT NOT NULL DEFAULT ''"},
		{"request_trace_json", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureTableColumn("session_usage", column.name, column.def); err != nil {
			return err
		}
	}
	// Enrich the existing one-row-per-answer summary. This adds no second
	// telemetry stream and therefore no extra writes during a completed turn.
	for _, column := range []struct {
		name string
		def  string
	}{
		{"tool_failures", "INTEGER NOT NULL DEFAULT 0"},
		{"steps", "INTEGER NOT NULL DEFAULT 0"},
		{"model_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"failed_model_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"canceled_model_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"background_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"helper_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"aux_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"aux_us", "INTEGER NOT NULL DEFAULT 0"},
		{"phases_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"file_changes_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"tool_diag_json", "TEXT NOT NULL DEFAULT ''"},
		{"checkpoint_binding", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureTableColumn("session_turns", column.name, column.def); err != nil {
			return err
		}
	}
	for _, column := range []string{"ctx_tool_tokens", "has_context_estimate", "duration_ms", "ttft_ms", "has_timing"} {
		if err := s.ensureTableColumn("billing_usage", column, "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	// Editing a safe merged batch invalidates its cached merge status.
	for _, column := range []string{"commands_run", "checks_run"} {
		if err := s.ensureTableColumn("session_workers", column, "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	// Worker listings filter by session and status and sort by time without
	// a temp-file sort over transcript-sized rows.
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_session_workers_updated ON session_workers(session_id, updated_at)`); err != nil {
		return err
	}
	if err := s.ensureTableColumn("prompt_queue", "merge_dirty", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Queued prompts keep the same attachment paths /api/chat receives.
	if err := s.ensureTableColumn("prompt_queue", "attachments_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	// Rows another loop saved inside a projection's range that the projection
	// does not contain (a worker report saved by a detached loop while a newer
	// run worked): ReadModelContext adds them back (feature_projection.go).
	if err := s.ensureTableColumn("session_context_projections", "foreign_seqs", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.migrateToolTimings(); err != nil {
		return fmt.Errorf("tool timings: %w", err)
	}
	if err := s.migrateRawBillingUsage(context.Background()); err != nil {
		return err
	}
	if err := s.migrateBillingUsageDetails(context.Background()); err != nil {
		return err
	}
	if err := s.migrateLegacyBillingAggregates(context.Background()); err != nil {
		return err
	}
	return s.ensureMessagesFTS()
}

func scanSession(row *sql.Row) (Session, error) {
	var sess Session
	var created, updated int64
	err := row.Scan(&sess.ID, &sess.Cwd, &sess.Title, &sess.Model, &sess.Provider, &sess.ReasoningEffort, &sess.ParentID, &created, &updated, &sess.MessageCount, &sess.TokenIn, &sess.TokenOut)
	if err != nil {
		return Session{}, err
	}
	sess.CreatedAt = time.Unix(0, created).UTC()
	sess.UpdatedAt = time.Unix(0, updated).UTC()
	return sess, nil
}

func scanAll(rows *sql.Rows, limit int) ([]Session, error) {
	var out []Session
	for rows.Next() {
		var sess Session
		var created, updated int64
		if err := rows.Scan(&sess.ID, &sess.Cwd, &sess.Title, &sess.Model, &sess.Provider, &sess.ReasoningEffort, &sess.ParentID, &created, &updated, &sess.MessageCount, &sess.TokenIn, &sess.TokenOut); err != nil {
			return nil, err
		}
		sess.CreatedAt = time.Unix(0, created).UTC()
		sess.UpdatedAt = time.Unix(0, updated).UTC()
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) ensureSessionColumn(name, definition string) error {
	return s.ensureTableColumn("sessions", name, definition)
}

func (s *Store) ensureTableColumn(table, name, definition string) error {
	if table != "messages" && table != "sessions" && table != "session_turns" && table != "session_usage" && table != "billing_usage" && table != "prompt_queue" && table != "session_workers" && table != "session_context_projections" {
		return fmt.Errorf("unsupported migration table %q", table)
	}
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return fmt.Errorf("%s columns: %w", table, err)
	}
	found := false
	for rows.Next() {
		var cid, notNull, pk int
		var column, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &column, &typ, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return fmt.Errorf("%s columns scan: %w", table, err)
		}
		if column == name {
			found = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + name + ` ` + definition); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, name, err)
	}
	return nil
}

// newID returns a 16-character hex id.
func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read on modernc.org/sqlite is not used here.
		// We fall back to time-based id, which is good enough
		// for session uniqueness in practice.
		ts := time.Now().UTC().UnixNano()
		return fmt.Sprintf("%016x", ts)
	}
	return hex.EncodeToString(b[:])
}

// nullable returns sql.NullString for an empty string.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ErrNotFound is returned by Get/LastForCwd when the id/cwd
// has no matching row.
var ErrNotFound = sql.ErrNoRows

// IsNotFound reports whether err comes from a missing row.
func IsNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// firstLine returns the first line of s (used to format
// error messages without dumping the full SQL).
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
