package session

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"supercli/internal/llm"
)

// Writer adapts a Store to the agent.SessionWriter interface
// for a specific session. The sessionID is captured at
// construction time so AppendMessage knows where to write.
type Writer struct {
	store            *Store
	sessionID        string
	userAppendMu     sync.Mutex
	firstUserReceipt atomic.Pointer[MessageReceipt]

	// known: which transcript rows this writer's loop can hold in its view
	// (SaveContextProjectionKnown). base < 0 means unknown (no tracking).
	knownMu sync.Mutex
	base    int
	own     []int
}

// MaintenanceRoot lets the loop coordinate idle housekeeping across processes.
func (w *Writer) MaintenanceRoot() string { return w.store.Root() }

// NewWriter returns an agent.SessionWriter for the given
// session. Closing the session is the caller's responsibility.
func NewWriter(store *Store, sessionID string) *Writer {
	return &Writer{store: store, sessionID: sessionID, base: -1}
}

// NewWriterAt returns a Writer for a loop whose history holds every row of the
// session up to base (ReadModelContextAt's boundary; 0 for a new session).
// Its projections then record rows other loops save meanwhile as foreign, so
// the next read still shows them to the model.
func NewWriterAt(store *Store, sessionID string, base int) *Writer {
	return &Writer{store: store, sessionID: sessionID, base: base}
}

// AppendMessage encodes msg and writes it as the next message
// in the session.
func (w *Writer) AppendMessage(ctx context.Context, msg llm.Message) error {
	enc, err := FromMessage(msg)
	if err != nil {
		return fmt.Errorf("session.Writer.AppendMessage: %w", err)
	}
	enc.SessionID = w.sessionID
	if msg.Role == llm.RoleUser {
		// Serialize user inserts for this invocation so a later concurrent
		// insert cannot publish its sequence before the first committed one.
		w.userAppendMu.Lock()
		defer w.userAppendMu.Unlock()
	}
	receipt, err := w.store.AppendMessageWithReceipt(ctx, w.sessionID, enc)
	if err != nil {
		return err
	}
	w.knownMu.Lock()
	if w.base >= 0 {
		w.own = append(w.own, receipt.Seq)
	}
	w.knownMu.Unlock()
	if llm.IsConversationUserTurn(msg) && w.firstUserReceipt.Load() == nil {
		// User inserts are serialized above; publish one immutable pair so
		// readers cannot observe a sequence and ID from different messages.
		// Only a message the user sent counts: a worker report (user role)
		// handed to this run before Run committed the prompt must not become
		// the prompt's receipt (its attachments and checkpoint binding).
		w.firstUserReceipt.Store(&MessageReceipt{Seq: receipt.Seq, ID: receipt.ID})
	}
	return nil
}

// FirstUserSeq returns the first successfully committed user message written
// by this Writer invocation, or zero until one succeeds. Assistant/tool writes
// and later user notifications do not change it. New invocations need a fresh
// Writer even when they reuse the same session. The read performs no SQL.
func (w *Writer) FirstUserSeq() int { return w.FirstUserReceipt().Seq }

// FirstUserReceipt returns a copy of this invocation's first successfully
// committed user turn (worker reports and other user-role transport rows
// excluded), or the zero receipt until one succeeds. Later user
// notifications do not replace it, even if a rewind removes the original row.
// New invocations need a fresh Writer. The read is atomic and performs no SQL.
func (w *Writer) FirstUserReceipt() MessageReceipt {
	if receipt := w.firstUserReceipt.Load(); receipt != nil {
		return *receipt
	}
	return MessageReceipt{}
}

// SaveContextProjection persists the loop's provider-visible view while
// leaving the full transcript intact.
func (w *Writer) SaveContextProjection(ctx context.Context, msgs []llm.Message) error {
	w.knownMu.Lock()
	base, own := w.base, append([]int(nil), w.own...)
	w.knownMu.Unlock()
	return w.store.SaveContextProjectionKnown(ctx, w.sessionID, msgs, base, own)
}

// UpdateUsage records per-turn token counters on the session.
func (w *Writer) UpdateUsage(in, out int) error {
	return w.store.UpdateUsage(w.sessionID, in, out)
}

// UpdateUsageContext records counters within the turn completion deadline.
func (w *Writer) UpdateUsageContext(ctx context.Context, in, out int) error {
	return w.store.UpdateUsageContext(ctx, w.sessionID, in, out)
}

// TryUpdateUsage preserves counters after Stop without waiting for another DB writer.
func (w *Writer) TryUpdateUsage(ctx context.Context, in, out int) error {
	return w.store.TryUpdateUsage(ctx, w.sessionID, in, out)
}

// SessionID returns the session id the writer is bound to.
func (w *Writer) SessionID() string { return w.sessionID }
