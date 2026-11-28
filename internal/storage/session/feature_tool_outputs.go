package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	maxToolOutputBytes  = 16 * 1024 * 1024
	maxSavedOutputBytes = 64 * 1024 * 1024
	maxSavedOutputs     = 256
)

var (
	// Worker tool details (worker_ui_*) open from a card's activity rows. They
	// live as long as the conversation's snapshots can name them: a budget
	// per conversation, and over all conversations the least recently used
	// ones lose theirs first (never the conversation being written).
	maxWorkerDetailsPerSession     = 5000
	maxWorkerDetailBytesPerSession = int64(256 * 1024 * 1024)
	maxWorkerDetailBytesTotal      = int64(1024 * 1024 * 1024)
)

// SaveToolOutput retains one immutable output in the existing portable database.
// This is a bounded cache, not part of the model projection or full-text index.
// New results evict the oldest rows using only their small size metadata.
func (w *Writer) SaveToolOutput(ctx context.Context, handle, text string) error {
	if handle == "" || len(handle) > 96 || len(text) > maxToolOutputBytes {
		return fmt.Errorf("invalid tool output or size limit exceeded")
	}
	tx, err := w.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// SQLite text-to-BLOB casts use the database encoding. Determine it only
	// on the first save; unknown encodings retain the original byte binding.
	w.store.toolOutputEncodingOnce.Do(func() {
		var encoding string
		if err := tx.QueryRowContext(ctx, "PRAGMA encoding").Scan(&encoding); err == nil {
			w.store.toolOutputTextBindSafe = strings.EqualFold(encoding, "UTF-8")
		}
	})
	query := "INSERT INTO tool_outputs(handle,session_id,content,bytes) VALUES(?,?,?,?)"
	var content any
	if w.store.toolOutputTextBindSafe {
		query = "INSERT INTO tool_outputs(handle,session_id,content,bytes) VALUES(?,?,CAST(? AS BLOB),?)"
		content = text
	} else {
		content = []byte(text)
	}
	if _, err := tx.ExecContext(ctx, query, handle, w.sessionID, content, len(text)); err != nil {
		return err
	}
	if err := evictToolOutputs(ctx, tx, w.sessionID, strings.HasPrefix(handle, workerDetailHandlePrefix)); err != nil {
		return err
	}
	return tx.Commit()
}

const workerDetailHandlePrefix = "worker_ui_"

// evictToolOutputs applies the retention budgets after one save. Human-only
// worker details have their own budget: opening complete tool results must
// not evict the model's read_output handles, and the reverse.
func evictToolOutputs(ctx context.Context, tx *sql.Tx, sessionID string, workerDetail bool) error {
	if !workerDetail {
		_, err := tx.ExecContext(ctx, `DELETE FROM tool_outputs WHERE id IN (
  SELECT id FROM (
   SELECT id, ROW_NUMBER() OVER (ORDER BY id DESC) AS position, SUM(bytes) OVER (ORDER BY id DESC) AS total_bytes
   FROM tool_outputs WHERE substr(handle,1,10) != 'worker_ui_' AND substr(handle,1,11) != 'worker_act_'
  ) WHERE position > ? OR total_bytes > ?
 )`, maxSavedOutputs, maxSavedOutputBytes)
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tool_outputs WHERE id IN (
  SELECT id FROM (
   SELECT id, ROW_NUMBER() OVER (ORDER BY id DESC) AS position, SUM(bytes) OVER (ORDER BY id DESC) AS total_bytes
   FROM tool_outputs WHERE session_id = ? AND substr(handle,1,10) = 'worker_ui_'
  ) WHERE position > ? OR total_bytes > ?
 )`, sessionID, maxWorkerDetailsPerSession, maxWorkerDetailBytesPerSession); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM tool_outputs WHERE substr(handle,1,10) = 'worker_ui_' AND session_id IN (
  SELECT session_id FROM (
   SELECT session_id, SUM(total) OVER (ORDER BY last_id DESC) AS running FROM (
    SELECT session_id, MAX(id) AS last_id, SUM(bytes) AS total FROM tool_outputs
    WHERE substr(handle,1,10) = 'worker_ui_' GROUP BY session_id
   )
  ) WHERE running > ? AND session_id != ?
 )`, maxWorkerDetailBytesTotal, sessionID)
	return err
}

// ReadToolOutput resolves an opaque reference carried by conversation history.
// References may come from a resumed/forked session or a worker, so lookup uses
// the handle rather than the currently selected session. There is no list API.
// Deleting the owning session removes its cache rows; evicted references expire.
func (w *Writer) ReadToolOutput(ctx context.Context, handle string) (string, error) {
	// Request text at the driver boundary so Scan does not copy a Go blob
	// into a second string. The stored BLOB and its byte-based limits stay
	// unchanged; embedded NUL and non-UTF-8 bytes are preserved.
	var text string
	err := w.store.db.QueryRowContext(ctx, "SELECT CAST(content AS TEXT) FROM tool_outputs WHERE handle = ?", handle).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("unknown or expired output handle %q", handle)
	}
	if err != nil {
		return "", err
	}
	return text, nil
}

// ReadSessionToolOutput is the human transcript reader. Unlike model handles,
// its caller cannot select outputs owned by another session or a large blob.
func (s *Store) ReadSessionToolOutput(ctx context.Context, sessionID, handle string, limit int) (string, error) {
	if sessionID == "" || handle == "" || limit < 1 || limit > maxToolOutputBytes {
		return "", fmt.Errorf("invalid session output reference")
	}
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT CAST(content AS TEXT) FROM tool_outputs WHERE session_id = ? AND handle = ? AND bytes <= ? AND length(CAST(content AS BLOB)) <= ?`, sessionID, handle, limit, limit).Scan(&text)
	return text, err
}
