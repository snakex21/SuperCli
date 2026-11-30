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
	// Live progress of a run (run_updated) or of a conversation's background
	// workers (background_agents): model steps, tokens and, for a run, the
	// tool that runs now. Counted in memory from the run's own events and
	// usage; nothing is read from the database for them.
	Steps  int    `json:"steps,omitempty"`
	TokIn  int    `json:"tok_in,omitempty"`
	TokOut int    `json:"tok_out,omitempty"`
	Tool   string `json:"tool,omitempty"`
	// Workers (snapshot): conversations whose background workers run, with
	// their project, title, start and progress ("Running now" list).
	Workers []syncFrame `json:"workers,omitempty"`
}

// syncProgressEvery bounds how often live counters are published per run
// or conversation: a burst of tools or usage reports is one frame.
const syncProgressEvery = time.Second

// progressThrottle runs publish at most once per syncProgressEvery; a change
// inside the window is published once at its end (never lost).
type progressThrottle struct {
	mu    sync.Mutex
	last  time.Time
	timer *time.Timer
}

func (t *progressThrottle) do(publish func()) {
	t.mu.Lock()
	if t.timer != nil {
		t.mu.Unlock()
		return // a trailing publish is already scheduled
	}
	wait := syncProgressEvery - time.Since(t.last)
	if wait <= 0 {
		t.last = time.Now()
		t.mu.Unlock()
		publish()
		return
	}
	t.timer = time.AfterFunc(wait, func() {
		t.mu.Lock()
		t.timer, t.last = nil, time.Now()
		t.mu.Unlock()
		publish()
	})
	t.mu.Unlock()
}

func (t *progressThrottle) stop() {
	t.mu.Lock()
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.mu.Unlock()
}

type syncIdentity struct{ turnID, clientID string }
type syncIdentityKey struct{}
type liveSyncRun struct {
	info     syncFrame
	events   []wireEvent
	cancel   context.CancelFunc
	terminal bool
	// Tool calls still running (id -> name, in start order): the latest
	// one is the run's current tool.
	openTools map[string]string
	toolOrder []string
	progress  progressThrottle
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
	// Project, title, start and progress of conversations whose background
	// workers run (keys follow backgroundCounts).
	backgroundInfo map[string]syncFrame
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
	if run.noteTool(event) {
		h.progressLocked(run)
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

// noteTool follows the run's running tool calls; true when the current tool
// changed.
func (run *liveSyncRun) noteTool(event wireEvent) bool {
	switch event.Type {
	case "tool_call":
		if event.ID == "" {
			return false
		}
		if run.openTools == nil {
			run.openTools = map[string]string{}
		}
		if _, open := run.openTools[event.ID]; !open {
			run.toolOrder = append(run.toolOrder, event.ID)
		}
		run.openTools[event.ID] = event.Name
	case "tool_result":
		if _, open := run.openTools[event.ID]; !open {
			return false
		}
		delete(run.openTools, event.ID)
		for i, id := range run.toolOrder {
			if id == event.ID {
				run.toolOrder = append(run.toolOrder[:i], run.toolOrder[i+1:]...)
				break
			}
		}
	default:
		return false
	}
	tool := ""
	if n := len(run.toolOrder); n > 0 {
		tool = run.openTools[run.toolOrder[n-1]]
	}
	changed := tool != run.info.Tool
	run.info.Tool = tool
	return changed
}

// progressLocked publishes the run's live counters (run_updated), at most
// once per syncProgressEvery. Caller holds h.mu; the publish takes it again
// on its own goroutine or timer.
func (h *syncHub) progressLocked(run *liveSyncRun) {
	session := run.info.SessionID
	publish := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.runs[session] != run {
			return
		}
		update := run.info
		update.Type, update.Prompt = "run_updated", ""
		h.publishLocked(update)
	}
	go run.progress.do(publish)
}

// usage adds one model call of the run to its live counters.
func (h *syncHub) usage(run *liveSyncRun, in, out int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if run == nil || h.runs[run.info.SessionID] != run {
		return
	}
	run.info.Steps++
	run.info.TokIn += in
	run.info.TokOut += out
	h.progressLocked(run)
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
	run.progress.stop()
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
	for id, n := range h.backgroundCounts {
		info := h.backgroundInfo[id]
		info.Type, info.SessionID, info.Count = "", id, n
		snapshot.Workers = append(snapshot.Workers, info)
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
// details (optional) carry the conversation's project and title and the
// workers' live steps/tokens; the start time is the first frame's with
// workers running. An unchanged count and progress publish nothing.
func (h *syncHub) backgroundAgents(session string, count int, details ...syncFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.backgroundCounts == nil {
		h.backgroundCounts = map[string]int{}
	}
	if h.backgroundInfo == nil {
		h.backgroundInfo = map[string]syncFrame{}
	}
	frame := syncFrame{Type: "background_agents", SessionID: session, Count: count}
	if count > 0 {
		old, known := h.backgroundInfo[session]
		info := old
		if len(details) > 0 {
			d := details[0]
			if d.ProjectPath != "" || d.Title != "" {
				info.ProjectPath, info.ProjectName, info.Title = d.ProjectPath, d.ProjectName, d.Title
			}
			info.Steps, info.TokIn, info.TokOut = d.Steps, d.TokIn, d.TokOut
		}
		if info.StartedAtMS == 0 {
			info.StartedAtMS = time.Now().UnixMilli()
		}
		if known && h.backgroundCounts[session] == count && sameBackgroundInfo(old, info) {
			return
		}
		h.backgroundCounts[session] = count
		h.backgroundInfo[session] = info
		frame.ProjectPath, frame.ProjectName, frame.Title = info.ProjectPath, info.ProjectName, info.Title
		frame.StartedAtMS, frame.Steps, frame.TokIn, frame.TokOut = info.StartedAtMS, info.Steps, info.TokIn, info.TokOut
	} else {
		delete(h.backgroundCounts, session)
		delete(h.backgroundInfo, session)
	}
	h.publishLocked(frame)
}

func sameBackgroundInfo(a, b syncFrame) bool {
	return a.ProjectPath == b.ProjectPath && a.ProjectName == b.ProjectName && a.Title == b.Title &&
		a.StartedAtMS == b.StartedAtMS && a.Steps == b.Steps && a.TokIn == b.TokIn && a.TokOut == b.TokOut
}

// backgroundKnown reports whether the conversation's running workers already
// have their project and title (a progress update then needs no lookup).
func (h *syncHub) backgroundKnown(session string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	info, ok := h.backgroundInfo[session]
	return ok && (info.ProjectPath != "" || info.Title != "")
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
