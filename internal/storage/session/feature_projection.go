package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"supercli/internal/llm"
)

// SaveContextProjection stores the exact message view currently sent to
// the model and the last transcript sequence it covers. Full messages
// remain untouched in messages for UI/export/search.
func (s *Store) SaveContextProjection(ctx context.Context, sessionID string, msgs []llm.Message) error {
	return s.SaveContextProjectionKnown(ctx, sessionID, msgs, -1, nil)
}

// SaveContextProjectionKnown is SaveContextProjection for a writer that knows
// which rows its view can contain: every row up to base (the history it was
// built from) and the rows it appended itself (own). Any other row inside the
// covered range was saved by another loop of the conversation while this one
// worked - a worker report a detached loop stored - and is not in msgs. It is
// recorded as foreign, and ReadModelContext adds it back after the view, so
// a projection never hides a row it does not contain. base < 0: unknown, no
// tracking (the earlier behaviour).
func (s *Store) SaveContextProjectionKnown(ctx context.Context, sessionID string, msgs []llm.Message, base int, own []int) error {
	for i, m := range msgs {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("projection message %d: %w", i, err)
		}
	}
	raw, err := json.Marshal(msgs)
	if err != nil {
		return fmt.Errorf("projection marshal: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var through int
	if err := tx.QueryRowContext(ctx, `SELECT IFNULL(MAX(seq), 0) FROM messages WHERE session_id = ?`, sessionID).Scan(&through); err != nil {
		return fmt.Errorf("projection boundary: %w", err)
	}
	foreign := ""
	if base >= 0 && through > base {
		mine := make(map[int]bool, len(own))
		for _, seq := range own {
			mine[seq] = true
		}
		rows, err := tx.QueryContext(ctx, `SELECT seq FROM messages WHERE session_id = ? AND seq > ? AND seq <= ? ORDER BY seq`, sessionID, base, through)
		if err != nil {
			return fmt.Errorf("projection foreign rows: %w", err)
		}
		var seqs []int
		for rows.Next() {
			var seq int
			if err := rows.Scan(&seq); err != nil {
				rows.Close()
				return fmt.Errorf("projection foreign rows: %w", err)
			}
			if !mine[seq] {
				seqs = append(seqs, seq)
			}
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("projection foreign rows: %w", err)
		}
		if len(seqs) > 0 {
			b, err := json.Marshal(seqs)
			if err != nil {
				return fmt.Errorf("projection foreign rows: %w", err)
			}
			foreign = string(b)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO session_context_projections(session_id, through_seq, messages_json, updated_at, foreign_seqs)
		VALUES(?,?,?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET
			through_seq=excluded.through_seq,
			messages_json=excluded.messages_json,
			updated_at=excluded.updated_at,
			foreign_seqs=excluded.foreign_seqs`, sessionID, through, raw, time.Now().UTC().UnixNano(), foreign); err != nil {
		return fmt.Errorf("projection save: %w", err)
	}
	return tx.Commit()
}

// ReadModelContext returns the last saved model projection plus messages
// appended after its boundary. A missing or corrupt projection fails open
// to the full transcript: resume must remain usable even after disk damage.
func (s *Store) ReadModelContext(ctx context.Context, sessionID string) ([]llm.Message, error) {
	msgs, _, err := s.ReadModelContextAt(ctx, sessionID)
	return msgs, err
}

// ReadModelContextAt is ReadModelContext plus the last transcript sequence the
// returned view contains (0 for an empty conversation), read in the same
// snapshot: a Writer built from this view passes it to
// SaveContextProjectionKnown as its base.
func (s *Store) ReadModelContextAt(ctx context.Context, sessionID string) ([]llm.Message, int, error) {
	// Projection and tail must share a snapshot. A concurrent truncate invalidates
	// the stored projection and can reuse sequence numbers for a new branch.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var through int
	var raw []byte
	var foreignRaw string
	err = tx.QueryRowContext(ctx, `SELECT through_seq, messages_json, foreign_seqs FROM session_context_projections WHERE session_id = ?`, sessionID).Scan(&through, &raw, &foreignRaw)
	var out []llm.Message
	projected := err == nil && json.Unmarshal(raw, &out) == nil && validMessages(out)
	if !projected {
		out = nil
	}
	var boundary int
	if err := tx.QueryRowContext(ctx, `SELECT IFNULL(MAX(seq), 0) FROM messages WHERE session_id = ?`, sessionID).Scan(&boundary); err != nil {
		return nil, 0, err
	}
	if projected {
		foreign, err := readForeignMessages(ctx, tx, sessionID, through, foreignRaw)
		if err != nil {
			return nil, 0, err
		}
		out = appendForeign(out, foreign)
	}
	rows, err := readContextMessages(ctx, tx, sessionID, through, projected)
	if err != nil {
		return nil, 0, err
	}
	for i, row := range rows {
		m, err := row.ToMessage()
		if err != nil {
			return nil, 0, err
		}
		out = append(out, m)
		// Only this temporary SQL view owns the encoded slots. Decoded parts
		// have their own payloads, so release each raw row after conversion.
		rows[i] = Encoded{}
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	for i := range out {
		out[i] = out[i].WithoutWorkerActivity()
	}
	return s.externalizeModelImages(sessionID, out), boundary, nil
}

// readForeignMessages loads the rows a projection recorded as foreign (saved
// by another loop inside its range, not in its view), in transcript order.
// Rows a rewind removed are simply absent.
func readForeignMessages(ctx context.Context, tx *sql.Tx, sessionID string, through int, raw string) ([]llm.Message, error) {
	if raw == "" {
		return nil, nil
	}
	var seqs []int
	if json.Unmarshal([]byte(raw), &seqs) != nil {
		return nil, nil
	}
	var out []llm.Message
	for _, seq := range seqs {
		if seq > through {
			continue
		}
		var m Encoded
		err := tx.QueryRowContext(ctx, `SELECT session_id, seq, role, content, IFNULL(parts_json,''), IFNULL(tool_call_id,''), IFNULL(tool_calls_json,''), IFNULL(name,''), IFNULL(origin_json,'') FROM messages WHERE session_id = ? AND seq = ?`, sessionID, seq).
			Scan(&m.SessionID, &m.Seq, &m.Role, &m.Content, &m.PartsJSON, &m.ToolCallID, &m.ToolCallsJSON, &m.Name, &m.OriginJSON)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		msg, err := m.ToMessage()
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

// appendForeign adds foreign rows after the projected view, skipping any the
// view already holds (a loop that later read the row into its history).
func appendForeign(view, foreign []llm.Message) []llm.Message {
	if len(foreign) == 0 {
		return view
	}
	have := make(map[string]int, len(view))
	for _, m := range view {
		have[foreignKey(m)]++
	}
	for _, m := range foreign {
		key := foreignKey(m)
		if have[key] > 0 {
			have[key]--
			continue
		}
		view = append(view, m)
	}
	return view
}

func foreignKey(m llm.Message) string {
	return string(m.Role) + "\x00" + m.Name + "\x00" + m.ToolCallID + "\x00" + m.TextOnly().Content
}

func readContextMessages(ctx context.Context, tx *sql.Tx, sessionID string, through int, projected bool) ([]Encoded, error) {
	query := `SELECT session_id, seq, role, content, IFNULL(parts_json,''), IFNULL(tool_call_id,''), IFNULL(tool_calls_json,''), IFNULL(name,''), IFNULL(origin_json,'') FROM messages WHERE session_id = ?`
	args := []any{sessionID}
	if projected {
		query += " AND seq > ?"
		args = append(args, through)
	}
	query += " ORDER BY seq ASC"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Encoded
	for rows.Next() {
		var m Encoded
		if err := rows.Scan(&m.SessionID, &m.Seq, &m.Role, &m.Content, &m.PartsJSON, &m.ToolCallID, &m.ToolCallsJSON, &m.Name, &m.OriginJSON); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func validMessages(msgs []llm.Message) bool {
	for _, m := range msgs {
		if m.Validate() != nil {
			return false
		}
	}
	return true
}
