package session

import (
	"context"
	"encoding/json"

	"supercli/internal/llm"
)

// ModelContextFromTranscript reuses an already decoded transcript during UI
// resume. It avoids a second full SQL read and JSON decode of every message.
func (s *Store) ModelContextFromTranscript(ctx context.Context, id string, msgs []llm.Message, seqs []int) ([]llm.Message, error) {
	var through int
	var raw []byte
	var foreignRaw string
	err := s.db.QueryRowContext(ctx, "SELECT through_seq, messages_json, foreign_seqs FROM session_context_projections WHERE session_id = ?", id).Scan(&through, &raw, &foreignRaw)
	var projected []llm.Message
	if err != nil || json.Unmarshal(raw, &projected) != nil || !validMessages(projected) {
		return s.externalizeModelImages(id, append([]llm.Message(nil), msgs...)), ctx.Err()
	}
	// Rows another loop saved inside the projection's range (not in it) follow
	// the view, as in ReadModelContext.
	foreign := map[int]bool{}
	var foreignSeqs []int
	if foreignRaw != "" && json.Unmarshal([]byte(foreignRaw), &foreignSeqs) == nil {
		for _, seq := range foreignSeqs {
			foreign[seq] = true
		}
	}
	var extra []llm.Message
	for i, msg := range msgs {
		if i < len(seqs) && seqs[i] <= through && foreign[seqs[i]] {
			extra = append(extra, msg)
		}
	}
	projected = appendForeign(projected, extra)
	for i, msg := range msgs {
		if i < len(seqs) && seqs[i] > through {
			projected = append(projected, msg)
		}
	}
	return s.externalizeModelImages(id, projected), ctx.Err()
}
