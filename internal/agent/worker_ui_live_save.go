package agent

import (
	"context"
	"encoding/json"
	"time"
)

// The UI journal of a running worker otherwise reaches storage only with its
// report. A run cut short by an app restart or crash then left its card with
// no tool history at all. It is saved every so often during the run instead
// (one row per worker, replaced in place), and dropped once a report carries
// it.

type workerLiveActivityStore interface {
	SaveWorkerLiveActivity(ctx context.Context, workerID string, data []byte) error
	DeleteWorkerLiveActivity(ctx context.Context, workerID string) error
}

var workerLiveSaveEvery = 30 * time.Second

type workerLiveSaver struct {
	store workerLiveActivityStore
	w     *Worker
	ui    *workerUIActivity
	last  time.Time
	calls int // calls+results seen at the last save
	seen  int
	saved bool
}

func newWorkerLiveSaver(w *Worker, ui *workerUIActivity) *workerLiveSaver {
	if w == nil || w.Loop == nil || ui == nil {
		return nil
	}
	store, _ := w.Loop.toolOutputs.(workerLiveActivityStore)
	if store == nil {
		return nil
	}
	return &workerLiveSaver{store: store, w: w, ui: ui, last: time.Now()}
}

// note counts one journal change and saves when the interval has passed.
func (s *workerLiveSaver) note(now time.Time) {
	if s == nil {
		return
	}
	s.seen++
	if s.seen == s.calls || now.Sub(s.last) < workerLiveSaveEvery {
		return
	}
	s.last, s.calls = now, s.seen
	var snapshot workerUIActivity
	s.w.stateMu.RLock()
	snapshot = *s.ui
	snapshot.Calls = append([]workerUIToolCall(nil), s.ui.Calls...)
	s.w.stateMu.RUnlock()
	data := snapshot.encode()
	if len(data) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.store.SaveWorkerLiveActivity(ctx, s.w.ID, data) == nil {
		s.saved = true
	}
}

// finish drops the saved journal when the run ended with a report that holds
// it. An interrupted run (its runner gone) keeps it for the card.
func (s *workerLiveSaver) finish(status string) {
	if s == nil || !s.saved || status == WorkerStatusInterrupted {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.store.DeleteWorkerLiveActivity(ctx, s.w.ID)
}

// SavedLiveActivityLoader reads the journal a worker's last unreported run saved.
type SavedLiveActivityLoader interface {
	LoadWorkerLiveActivity(ctx context.Context, sessionID, workerID string) ([]byte, error)
}

// validSavedLiveActivity accepts a saved journal only for this worker.
func validSavedLiveActivity(data []byte, workerID string) json.RawMessage {
	var probe struct {
		ID string `json:"id"`
	}
	if len(data) == 0 || json.Unmarshal(data, &probe) != nil || probe.ID != workerID {
		return nil
	}
	return data
}

// SavedWorkerActivity returns the journal a worker's last unreported run
// saved, for a card whose run was cut short (app restart).
func SavedWorkerActivity(ctx context.Context, loader SavedLiveActivityLoader, sessionID, workerID string) json.RawMessage {
	if loader == nil {
		return nil
	}
	data, err := loader.LoadWorkerLiveActivity(ctx, sessionID, workerID)
	if err != nil {
		return nil
	}
	return validSavedLiveActivity(data, workerID)
}
