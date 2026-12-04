package session

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// A conversation's grant for automatic worker resumes, with the per-worker
// count of today's automatic resumes. One small row in tool_outputs under the
// never-evicted "worker_act_" prefix: it goes with the conversation and needs
// no schema change.

type autoResumeState struct {
	Granted   bool  `json:"granted"`
	GrantedAt int64 `json:"granted_at,omitempty"`
	// Day/Counts: the single window of earlier versions (read once and moved
	// into Windows).
	Day    string         `json:"day,omitempty"`
	Counts map[string]int `json:"counts,omitempty"`
	// Windows are the per-worker counts of each counting window (a day, a
	// kind and a day, an interruption, a loop mark). Each window counts on
	// its own: a resume counted in one window never resets another's count
	// (in 1.0.49 one shared window did, so alternating kinds reset the caps).
	// Order lists the windows oldest first; at most autoResumeWindows kept.
	Windows map[string]map[string]int `json:"windows,omitempty"`
	Order   []string                  `json:"order,omitempty"`
}

// autoResumeWindows bounds the windows kept per conversation.
const autoResumeWindows = 32

// window returns the counts of window, created (and the oldest windows
// dropped) when needed.
func (st *autoResumeState) window(name string) map[string]int {
	if st.Day != "" && len(st.Counts) > 0 {
		if st.Windows == nil {
			st.Windows = map[string]map[string]int{}
		}
		if _, ok := st.Windows[st.Day]; !ok {
			st.Windows[st.Day] = st.Counts
			st.Order = append(st.Order, st.Day)
		}
	}
	st.Day, st.Counts = "", nil
	if st.Windows == nil {
		st.Windows = map[string]map[string]int{}
	}
	counts, ok := st.Windows[name]
	if !ok {
		counts = map[string]int{}
		st.Windows[name] = counts
		st.Order = append(st.Order, name)
		for len(st.Order) > autoResumeWindows {
			delete(st.Windows, st.Order[0])
			st.Order = st.Order[1:]
		}
	}
	return counts
}

func autoResumeHandle(sessionID string) string {
	sum := sha256.Sum256([]byte("auto-resume\x00" + sessionID))
	return WorkerActivityHandlePrefix + "grant_" + hex.EncodeToString(sum[:16])
}

func (s *Store) loadAutoResume(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, sessionID string) (autoResumeState, error) {
	var st autoResumeState
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT content FROM tool_outputs WHERE session_id = ? AND handle = ?`, sessionID, autoResumeHandle(sessionID)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	_ = json.Unmarshal(raw, &st)
	return st, nil
}

func saveAutoResume(ctx context.Context, tx *sql.Tx, sessionID string, st autoResumeState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tool_outputs(handle,session_id,content,bytes) VALUES(?,?,?,?)
  ON CONFLICT(handle) DO UPDATE SET content=excluded.content, bytes=excluded.bytes`, autoResumeHandle(sessionID), sessionID, data, len(data))
	return err
}

// AutoResumeGrant reports whether the conversation granted automatic resumes.
func (s *Store) AutoResumeGrant(ctx context.Context, sessionID string) (bool, error) {
	if s == nil || s.db == nil || sessionID == "" {
		return false, nil
	}
	st, err := s.loadAutoResume(ctx, s.db, sessionID)
	return st.Granted, err
}

// SetAutoResumeGrant turns the conversation's grant on or off.
func (s *Store) SetAutoResumeGrant(ctx context.Context, sessionID string, on bool) error {
	return s.updateAutoResume(ctx, sessionID, func(st *autoResumeState) error {
		st.Granted = on
		st.GrantedAt = 0
		if on {
			st.GrantedAt = time.Now().UnixMilli()
		}
		return nil
	})
}

// TakeAutoResume records one automatic resume of a worker for day when the
// worker has had fewer than limit today, and returns the new count; ok is
// false (nothing recorded) at the limit.
func (s *Store) TakeAutoResume(ctx context.Context, sessionID, workerID, day string, limit int) (count int, ok bool, err error) {
	err = s.updateAutoResume(ctx, sessionID, func(st *autoResumeState) error {
		counts := st.window(day)
		count = counts[workerID]
		if count >= limit {
			return nil
		}
		count++
		counts[workerID] = count
		ok = true
		return nil
	})
	return count, ok, err
}

// PeekAutoResume is the count TakeAutoResume would start from: the worker's
// automatic resumes in window so far (nothing recorded).
func (s *Store) PeekAutoResume(ctx context.Context, sessionID, workerID, window string) (int, error) {
	if s == nil || s.db == nil || sessionID == "" {
		return 0, nil
	}
	st, err := s.loadAutoResume(ctx, s.db, sessionID)
	if err != nil {
		return 0, err
	}
	if counts, ok := st.Windows[window]; ok {
		return counts[workerID], nil
	}
	if st.Day == window {
		return st.Counts[workerID], nil
	}
	return 0, nil
}

func (s *Store) updateAutoResume(ctx context.Context, sessionID string, change func(*autoResumeState) error) error {
	if s == nil || s.db == nil || sessionID == "" {
		return fmt.Errorf("auto resume: no conversation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := s.loadAutoResume(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	if err := change(&st); err != nil {
		return err
	}
	if err := saveAutoResume(ctx, tx, sessionID, st); err != nil {
		return err
	}
	return tx.Commit()
}
