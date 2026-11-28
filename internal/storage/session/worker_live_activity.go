package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// A running worker's tool journal is saved here every so often during its run
// (one row per worker, replaced in place). It is what a card shows after an
// app restart cut the run short, when no report carried the final journal.
// The row uses the never-evicted "worker_act_" prefix and goes with the
// session; a run that ends normally deletes it (its report holds the journal).

const workerLiveActivityLimit = 4 * 1024 * 1024

func workerLiveActivityHandle(sessionID, workerID string) string {
	sum := sha256.Sum256([]byte(sessionID + "\x00" + workerID))
	return WorkerActivityHandlePrefix + "live_" + hex.EncodeToString(sum[:16])
}

// SaveWorkerLiveActivity replaces the saved journal of one running worker.
func (w *Writer) SaveWorkerLiveActivity(ctx context.Context, workerID string, data []byte) error {
	if w == nil || w.store == nil || w.store.db == nil || w.sessionID == "" || workerID == "" {
		return fmt.Errorf("session.Writer.SaveWorkerLiveActivity: no session")
	}
	if len(data) == 0 || len(data) > workerLiveActivityLimit {
		return fmt.Errorf("worker live activity: invalid size %d", len(data))
	}
	_, err := w.store.db.ExecContext(ctx, `INSERT INTO tool_outputs(handle,session_id,content,bytes) VALUES(?,?,?,?)
  ON CONFLICT(handle) DO UPDATE SET content=excluded.content, bytes=excluded.bytes`,
		workerLiveActivityHandle(w.sessionID, workerID), w.sessionID, data, len(data))
	return err
}

// DeleteWorkerLiveActivity drops the saved journal once the run's report holds it.
func (w *Writer) DeleteWorkerLiveActivity(ctx context.Context, workerID string) error {
	if w == nil || w.store == nil || w.store.db == nil || w.sessionID == "" || workerID == "" {
		return nil
	}
	_, err := w.store.db.ExecContext(ctx, `DELETE FROM tool_outputs WHERE handle = ?`, workerLiveActivityHandle(w.sessionID, workerID))
	return err
}

// LoadWorkerLiveActivity returns the journal saved during a worker's last run
// that never reported (nil when there is none).
func (s *Store) LoadWorkerLiveActivity(ctx context.Context, sessionID, workerID string) ([]byte, error) {
	if s == nil || s.db == nil || sessionID == "" || workerID == "" {
		return nil, nil
	}
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT content FROM tool_outputs WHERE session_id = ? AND handle = ?`,
		sessionID, workerLiveActivityHandle(sessionID, workerID)).Scan(&data)
	if err != nil {
		return nil, nil
	}
	return data, nil
}
