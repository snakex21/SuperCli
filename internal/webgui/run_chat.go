package webgui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// chatRequest is the JSON body posted to /api/chat.
type chatRequest struct {
	Prompt              string   `json:"prompt"`
	TurnID              string   `json:"turn_id,omitempty"`
	ClientID            string   `json:"client_id,omitempty"`
	QueueTaskID         string   `json:"queue_task_id,omitempty"`
	SessionID           string   `json:"session_id,omitempty"`
	Attachments         []string `json:"attachments,omitempty"`
	Rewound             bool     `json:"rewound,omitempty"`
	RewindReason        string   `json:"rewind_reason,omitempty"`
	RewindFiles         bool     `json:"rewind_files,omitempty"`
	RewindFilesRestored bool     `json:"rewind_files_restored,omitempty"`
}

// handleChat runs one prompt and streams the agent's events back as
// Server-Sent Events. Each SSE "data:" line is one JSON wireEvent.
// The stream ends after a "done" or "error" event; the connection is
// kept open and flushed per event so the browser renders live.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	var queueClaim *queuedChatClaim
	claimTransferred := false
	if strings.TrimSpace(req.QueueTaskID) != "" {
		var err error
		queueClaim, err = s.claimQueuedChat(r.Context(), &req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if queueClaim == nil {
			// Another device owns (or already consumed) this durable task.
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: %s\n\n", (wireEvent{Type: "queue_claimed"}).marshal())
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			return
		}
		defer func() {
			if !claimTransferred {
				queueClaim.finish()
			}
		}()
	}
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.RewindReason = strings.TrimSpace(truncateRunes(req.RewindReason, 400))
	if req.Prompt == "" && len(req.Attachments) == 0 {
		http.Error(w, "empty prompt", http.StatusBadRequest)
		return
	}
	attachmentAddon, err := buildAttachmentAddon(s.eng.Home(), req.Attachments)
	if err != nil {
		http.Error(w, "invalid attachments: "+err.Error(), http.StatusBadRequest)
		return
	}
	directImages, err := buildDirectAttachmentImages(s.eng.Home(), req.Attachments)
	if err != nil {
		http.Error(w, "prepare attachment images: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.eng.mu.RLock()
	attachmentProvider := s.eng.prov
	s.eng.mu.RUnlock()
	directImages, attachmentAddon = attachmentInputsForProvider(attachmentProvider, directImages, attachmentAddon)
	if req.Prompt == "" {
		req.Prompt = "Inspect and describe the attached files."
	}
	visiblePrompt := req.Prompt
	if len(req.Attachments) > 0 {
		names := make([]string, 0, len(req.Attachments))
		for _, path := range req.Attachments {
			if name := filepath.Base(strings.TrimSpace(path)); name != "" && name != "." {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			visiblePrompt += "\n\n📎 " + strings.Join(names, ", ")
		}
	}
	// The Electron version saved personal declarations immediately
	// to its user-profile wiki page. Keep the same guarantee in the
	// Go web runtime: this deterministic path does not depend on the
	// model remembering to call a tool or on an end-of-task summary.
	// Memory off: no automatic user-fact capture either.
	if s.eng.memoryEnabledAt(s.eng.Home()) {
		s.eng.saveWebUserFacts(req.Prompt)
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	streamSessionID := strings.TrimSpace(req.SessionID)
	runCtx, cancelRun, finishRun := s.eng.beginChatRun(r.Context())
	if runCtx.Err() != nil {
		finishRun()
		http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
		return
	}
	completion, err := s.registerChatCompletion(req.TurnID, cancelRun)
	if err != nil {
		finishRun()
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if s.phone != nil && !isLocalRequest(r) {
		s.phone.manager.Touch()
	}
	deliveryCtx, detach := context.WithCancel(r.Context())
	defer detach()
	if s.phone != nil && !isLocalRequest(r) {
		active := s.phone.manager.ActiveContext()
		if active == nil {
			detach()
		} else {
			stop := context.AfterFunc(active, detach)
			defer stop()
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	frames := make(chan []byte, 128)
	claimTransferred = true
	go func() {
		defer queueClaim.finish()
		defer finishRun()
		defer close(frames)
		if completion != nil {
			defer func() {
				s.chatCompletions.Lock()
				completion.sessionID = streamSessionID
				close(completion.done)
				s.chatCompletions.Unlock()
			}()
		}
		finishActiveRun := s.eng.beginActiveRun()
		defer finishActiveRun()

		started := time.Now()
		eventCount := 0
		lastType := ""
		terminalSeen := false
		previousUserSeq := 0
		// The run reports the exact row of the prompt it committed. Attachments
		// belong to that row only, never to a worker report that the same turn
		// persisted later under the user transport role.
		var promptSeq atomic.Int64
		if len(req.Attachments) > 0 {
			if streamSessionID != "" {
				if store, storeErr := s.eng.sessionStore(); storeErr == nil {
					previousUserSeq, _ = store.LatestMessageSeq(runCtx, streamSessionID, "user")
				}
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := s.recordMessageAttachments(ctx, streamSessionID, previousUserSeq, int(promptSeq.Load()), req.Attachments); err != nil {
					log.Printf("persist chat attachments: %v", err)
				}
			}()
		}

		// A slow or disconnected browser drops delivery, never generation.
		emit := func(ev wireEvent) {
			if ev.Type == "session" && strings.TrimSpace(ev.SessionID) != "" {
				streamSessionID = strings.TrimSpace(ev.SessionID)
			}
			if ev.Type == "session_activity" {
				if ev.UserSeq > 0 && ev.UserMessageID != "" {
					promptSeq.CompareAndSwap(0, int64(ev.UserSeq))
				}
				queueClaim.accept()
				if completion != nil {
					s.chatCompletions.Lock()
					completion.sessionID = streamSessionID
					completion.accepted = true
					s.chatCompletions.Unlock()
				}
			}
			if len(ev.Images) > 0 {
				paths := make([]string, 0, len(ev.Images))
				for _, path := range ev.Images {
					if token := sessionImagePreviewPath(streamSessionID, path); token != "" {
						paths = append(paths, token)
					}
				}
				ev.Images = paths
			}
			eventCount++
			lastType = ev.Type
			if ev.Type == "done" || ev.Type == "error" {
				terminalSeen = true
			}
			if deliveryCtx.Err() != nil {
				return
			}
			select {
			case frames <- ev.marshal():
			default:
				detach()
			}
		}

		// Stop and engine shutdown are the only cancellation sources.
		userAddons := make([]string, 0, 2)
		if req.Rewound {
			rewindFeedback := "[rewind_feedback]\nThe user deliberately rejected and rewound the previous attempt. Reconsider the approach and do not repeat it without verification."
			if req.RewindFiles {
				rewindFeedback += "\nThe program also restored the affected workspace files to their checkpointed state."
			} else if req.RewindFilesRestored {
				rewindFeedback += "\nThe user reconsidered and restored the complete file version produced by the rejected attempt. Preserve that workspace state unless the new request requires changing it."
			}
			if req.RewindReason != "" {
				rewindFeedback += "\nUser-provided reason: " + req.RewindReason
			}
			rewindFeedback += "\n[/rewind_feedback]"
			userAddons = append(userAddons, rewindFeedback)
		}
		if attachmentAddon != "" {
			userAddons = append(userAddons, attachmentAddon)
		}
		if err := s.eng.runStreamWithImages(context.WithValue(runCtx, syncIdentityKey{}, syncIdentity{turnID: req.TurnID, clientID: req.ClientID}), visiblePrompt, req.SessionID, strings.Join(userAddons, "\n\n"), directImages, emit); err != nil {
			// Surface run-setup failures (provider/loop build) as a final
			// error frame so the UI can show them instead of a dead stream.
			if !terminalSeen {
				event := wireEvent{Type: "error", Err: err.Error()}
				if errors.Is(err, errNoActiveProvider) {
					event.ErrCode = "chat.noProvider"
					event.ErrName = s.runtimeAppName()
				} else if errors.Is(err, errSessionBusy) {
					event.ErrCode = "session.busy"
				}
				emit(event)
			}
			log.Printf("web chat ended with error: model=%q session=%q duration=%s events=%d err=%v", s.eng.ModelName(), req.SessionID, time.Since(started).Round(time.Millisecond), eventCount, err)
			return
		}
		// Defensive protocol guarantee: even if an agent/provider channel closes
		// cleanly without publishing DoneEvent or ErrorEvent, every browser stream
		// still ends with an explicit terminal frame. The shared UI runtime also
		// validates this contract so future proxy regressions cannot fail silently.
		if !terminalSeen {
			err := fmt.Errorf("agent event stream ended before a terminal event")
			emit(wireEvent{Type: "error", Err: err.Error()})
			log.Printf("web chat ended without terminal event: model=%q session=%q duration=%s events=%d", s.eng.ModelName(), req.SessionID, time.Since(started).Round(time.Millisecond), eventCount)
			return
		}
		log.Printf("web chat completed: model=%q session=%q duration=%s events=%d terminal=%t last=%q", s.eng.ModelName(), req.SessionID, time.Since(started).Round(time.Millisecond), eventCount, terminalSeen, lastType)
		if terminalSeen && lastType == "done" {
			signalNativeRunCompleted()
		}
	}()
	for {
		select {
		case <-deliveryCtx.Done():
			return
		case frame, ok := <-frames:
			if !ok {
				return
			}
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(w, "data: %s\n\n", frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// recordMessageAttachments binds paths to the message the user sent them with:
// promptSeq when the run reported its committed prompt, otherwise the first
// user-sent row after afterUserSeq. Worker notifications also use the user
// role; "the latest user row" would hand them the files (and, with real
// attachment records, human styling and a rewind button).
func (s *Server) recordMessageAttachments(ctx context.Context, sessionID string, afterUserSeq, promptSeq int, paths []string) error {
	if strings.TrimSpace(sessionID) == "" || len(paths) == 0 {
		return nil
	}
	store, err := s.eng.sessionStore()
	if err != nil {
		return err
	}
	seq := promptSeq
	if seq <= afterUserSeq {
		if seq, err = store.SentUserMessageSeq(ctx, sessionID, afterUserSeq); err != nil {
			return err
		}
	}
	if seq <= afterUserSeq {
		return fmt.Errorf("no persisted user message for attachment history")
	}
	return store.SaveMessageAttachments(ctx, sessionID, seq, paths)
}
