package webgui

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// syncFrame wraps the existing chat protocol. Snapshots and subscription are
// captured under one lock, so replay cannot lose or duplicate a live delta.
type syncFrame struct {
	Type        string `json:"type"`
	Kind        string `json:"kind,omitempty"`
	QueuePaused bool   `json:"queue_paused,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	Title       string `json:"title,omitempty"`
	// Auto marks a server-started automatic turn (background wake-up).
	Auto bool `json:"auto,omitempty"`
	// Count: running background agents (type background_agents).
	Count      int            `json:"count,omitempty"`
	Background map[string]int `json:"background,omitempty"`
	// Held: reports waiting at the automatic wake-up cap, per conversation
	// (snapshot); Limit is the cap (type background_wake_held).
	Held map[string]int `json:"held,omitempty"`
	// Questions: unanswered background-worker questions per conversation
	// (snapshot; type background_questions carries one Count).
	Questions   map[string]int `json:"questions,omitempty"`
	Limit       int            `json:"limit,omitempty"`
	State       string         `json:"state,omitempty"`
	StartedAtMS int64          `json:"started_at_ms,omitempty"`
	ServerNowMS int64          `json:"server_now_ms,omitempty"`
	SessionID   string         `json:"session_id,omitempty"`
	TurnID      string         `json:"turn_id,omitempty"`
	ClientID    string         `json:"client_id,omitempty"`
	Prompt      string         `json:"prompt,omitempty"`
	Event       *wireEvent     `json:"event,omitempty"`
	Runs        []syncFrame    `json:"runs,omitempty"`
	Events      []wireEvent    `json:"events,omitempty"`
}

type syncIdentity struct{ turnID, clientID string }
type syncIdentityKey struct{}
type liveSyncRun struct {
	info     syncFrame
	events   []wireEvent
	cancel   context.CancelFunc
	terminal bool
}
type syncSubscriber struct {
	session, client string
	events          chan syncFrame
}
type syncHub struct {
	mu       sync.Mutex
	closed   bool
	sequence uint64
	runs     map[string]*liveSyncRun
	// Running background agents per conversation, replayed in snapshots.
	backgroundCounts map[string]int
	// Reports held at the automatic wake-up cap per conversation, replayed
	// in snapshots so a refreshed view still shows the Resume banner.
	backgroundHeld map[string]int
	heldLimit      map[string]int
	// Unanswered background-worker questions per conversation.
	questionCounts map[string]int
	subscribers    map[*syncSubscriber]struct{}
}

func (h *syncHub) publishLocked(frame syncFrame) {
	frame.ServerNowMS = time.Now().UnixMilli()
	for sub := range h.subscribers {
		if frame.Type == "run_event" && (frame.SessionID != sub.session || (sub.client != "" && frame.ClientID == sub.client)) {
			continue
		}
		if frame.Type == "background_event" && frame.SessionID != sub.session {
			continue
		}
		select {
		case sub.events <- frame:
		default:
			// Never let a suspended phone block generation. Reconnect gets a snapshot.
			delete(h.subscribers, sub)
			close(sub.events)
		}
	}
}
func (h *syncHub) changed() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(syncFrame{Type: "sessions_changed"})
}

// dataChanged tells every connected view (all windows/devices, including the
// originating one) that persisted panel data of one kind changed. Browsers
// refetch only open views and skip re-rendering identical data.
func (h *syncHub) dataChanged(kind string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(syncFrame{Type: "data_changed", Kind: kind})
}
func (h *syncHub) start(session, prompt string, identity syncIdentity, cancel context.CancelFunc, details ...syncFrame) *liveSyncRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = make(map[string]*liveSyncRun)
	}
	h.sequence++
	if identity.turnID == "" {
		identity.turnID = "server-" + strconv.FormatUint(h.sequence, 10)
	}
	run := &liveSyncRun{info: syncFrame{Type: "run_started", StartedAtMS: time.Now().UnixMilli(), SessionID: session, TurnID: identity.turnID, ClientID: identity.clientID, Prompt: prompt}, cancel: cancel}
	if len(details) > 0 {
		run.info.ProjectPath, run.info.ProjectName, run.info.Title = details[0].ProjectPath, details[0].ProjectName, details[0].Title
		run.info.Auto = details[0].Auto
	}
	run.info.State = "running"
	h.runs[session] = run
	h.publishLocked(run.info)
	h.publishLocked(syncFrame{Type: "sessions_changed"})
	return run
}
func (h *syncHub) event(run *liveSyncRun, event wireEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs[run.info.SessionID] != run {
		return
	}
	if event.At == 0 {
		event.At = time.Now().UnixMilli()
	}
	if event.Type == "question_closed" {
		// Resolved questions must not reappear when another device reconnects.
		kept := run.events[:0]
		for _, old := range run.events {
			if old.Type == "question" && old.Question != nil && old.Question.ID == event.ID {
				continue
			}
			kept = append(kept, old)
		}
		run.events = kept
	}
	last := len(run.events) - 1
	if (event.Type == "message" || event.Type == "reasoning") && last >= 0 && run.events[last].Type == event.Type {
		run.events[last].Text += event.Text
		run.events[last].ReasoningTok += event.ReasoningTok
	} else {
		run.events = append(run.events, event)
	}
	if event.Type == "question" || event.Type == "question_closed" {
		run.info.State = "running"
		for _, pending := range run.events {
			if pending.Type == "question" {
				run.info.State = "waiting_answer"
				break
			}
		}
		update := run.info
		update.Type, update.Prompt = "run_updated", ""
		h.publishLocked(update)
	}
	if event.Type == "done" || event.Type == "error" {
		run.terminal = true
		if event.Type == "error" || event.QueuePaused {
			run.info.QueuePaused = true
		}
	}
	frame := run.info
	frame.Type, frame.Prompt, frame.Event = "run_event", "", &event
	h.publishLocked(frame)
}
func (h *syncHub) finish(run *liveSyncRun, err error) {
	if err != nil {
		h.mu.Lock()
		terminal := run.terminal
		h.mu.Unlock()
		if !terminal {
			h.event(run, wireEvent{Type: "error", Err: err.Error()})
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs[run.info.SessionID] != run {
		return
	}
	delete(h.runs, run.info.SessionID)
	run.events = nil
	frame := run.info
	frame.Type, frame.Prompt = "run_finished", ""
	h.publishLocked(frame)
	h.publishLocked(syncFrame{Type: "sessions_changed"})
}
func (h *syncHub) subscribe(session, client string) (*syncSubscriber, syncFrame, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subscribers == nil {
		h.subscribers = make(map[*syncSubscriber]struct{})
	}
	sub := &syncSubscriber{session: session, client: client, events: make(chan syncFrame, 128)}
	snapshot := syncFrame{Type: "snapshot", ServerNowMS: time.Now().UnixMilli(), Runs: []syncFrame{}}
	if len(h.backgroundCounts) > 0 {
		snapshot.Background = make(map[string]int, len(h.backgroundCounts))
		for id, n := range h.backgroundCounts {
			snapshot.Background[id] = n
		}
	}
	if len(h.backgroundHeld) > 0 {
		snapshot.Held = make(map[string]int, len(h.backgroundHeld))
		for id, n := range h.backgroundHeld {
			snapshot.Held[id] = n
			if snapshot.Limit == 0 {
				snapshot.Limit = h.heldLimit[id]
			}
		}
	}
	if len(h.questionCounts) > 0 {
		snapshot.Questions = make(map[string]int, len(h.questionCounts))
		for id, n := range h.questionCounts {
			snapshot.Questions[id] = n
		}
	}
	for id, run := range h.runs {
		snapshot.Runs = append(snapshot.Runs, run.info)
		if id == session && (client == "" || client != run.info.ClientID) {
			snapshot.Events = append([]wireEvent(nil), run.events...)
		}
	}
	if h.closed {
		close(sub.events)
	} else {
		h.subscribers[sub] = struct{}{}
	}
	return sub, snapshot, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subscribers[sub]; ok {
			delete(h.subscribers, sub)
			close(sub.events)
		}
	}
}
func (h *syncHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for sub := range h.subscribers {
		delete(h.subscribers, sub)
		close(sub.events)
	}
}

func (h *syncHub) stop(session, turn string) bool {
	h.mu.Lock()
	run := h.runs[session]
	if run == nil || run.info.TurnID != turn {
		h.mu.Unlock()
		return false
	}
	run.info.QueuePaused = true
	cancel := run.cancel
	h.mu.Unlock()
	cancel()
	return true
}

// background publishes a worker event of a conversation that has no live run
// (a detached background agent) to every view of that conversation.
func (h *syncHub) background(session string, event wireEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if event.At == 0 {
		event.At = time.Now().UnixMilli()
	}
	h.publishLocked(syncFrame{Type: "background_event", SessionID: session, Event: &event})
}

// backgroundQuestions publishes how many background-worker questions of one
// conversation wait for an answer (session list badge).
func (h *syncHub) backgroundQuestions(session string, count int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.questionCounts == nil {
		h.questionCounts = map[string]int{}
	}
	if count > 0 {
		h.questionCounts[session] = count
	} else {
		delete(h.questionCounts, session)
	}
	h.publishLocked(syncFrame{Type: "background_questions", SessionID: session, Count: count})
}

// backgroundAgents publishes the running background-agent count of one
// conversation to every view (sidebar/composer badge).
func (h *syncHub) backgroundAgents(session string, count int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.backgroundCounts == nil {
		h.backgroundCounts = map[string]int{}
	}
	if count > 0 {
		h.backgroundCounts[session] = count
	} else {
		delete(h.backgroundCounts, session)
	}
	h.publishLocked(syncFrame{Type: "background_agents", SessionID: session, Count: count})
}

// benchSlot publishes who holds a conversation's bench slot ("" = free).
func (h *syncHub) benchSlot(session, holder string, since time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	frame := syncFrame{Type: "bench_slot", SessionID: session, State: holder}
	if holder != "" {
		frame.StartedAtMS = since.UnixMilli()
	}
	h.publishLocked(frame)
}

// backgroundState copies the running background-agent and held-report
// counts per conversation.
func (h *syncHub) backgroundState() (running, held map[string]int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	running, held = map[string]int{}, map[string]int{}
	for id, n := range h.backgroundCounts {
		running[id] = n
	}
	for id, n := range h.backgroundHeld {
		held[id] = n
	}
	return running, held
}

// backgroundWakeHeld publishes that a conversation's automatic wake-ups are
// paused at the cap (unseen > 0: reports waiting) or resumed (unseen == 0).
func (h *syncHub) backgroundWakeHeld(session string, unseen, limit int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.backgroundHeld == nil {
		h.backgroundHeld = map[string]int{}
		h.heldLimit = map[string]int{}
	}
	if unseen > 0 {
		h.backgroundHeld[session] = unseen
		h.heldLimit[session] = limit
	} else {
		if _, ok := h.backgroundHeld[session]; !ok {
			return
		}
		delete(h.backgroundHeld, session)
		delete(h.heldLimit, session)
	}
	h.publishLocked(syncFrame{Type: "background_wake_held", SessionID: session, Count: unseen, Limit: limit})
}
