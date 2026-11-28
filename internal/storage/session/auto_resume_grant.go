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
	// Day is the local date the counts belong to; another day starts at zero.
	Day    string         `json:"day,omitempty"`
	Counts map[string]int `json:"counts,omitempty"`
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
		if st.Day != day {
			st.Day, st.Counts = day, nil
		}
		if st.Counts == nil {
			st.Counts = map[string]int{}
		}
		count = st.Counts[workerID]
		if count >= limit {
			return nil
		}
		count++
		st.Counts[workerID] = count
		ok = true
		return nil
	})
	return count, ok, err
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
