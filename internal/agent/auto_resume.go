package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"supercli/internal/tools"
)

// User-approved automatic resume (Minecraft-session audit). By default an
// automatic turn (no user message) never resumes a worker: that is the
// user's decision (status_turn.go). The user can delegate it: the setting
// "Automatyczne wznawianie workerów" (auto_resume_workers, off by default)
// allows it at all, and a per-conversation grant turns it on for one
// conversation. The coordinator may switch the grant on with the
// worker_auto_resume tool, only in a turn the user wrote, never from an
// automatic turn; the GUI shows the grant with a toggle to revoke it.
//
// With both on, an automatic turn may resume workers that stopped on a usage
// limit, a network error, the no-progress watchdog, an app restart or a
// transient provider error. Never a worker the user (or task_stop) stopped,
// never a genuine task failure, and at most N automatic resumes per worker
// per day. Each one is logged and shown as a notice in the chat.

// DefaultAutoResumePerDay caps automatic resumes of one worker per day.
const DefaultAutoResumePerDay = 3

// AutoResumeStore keeps the per-conversation grant and the daily counts.
type AutoResumeStore interface {
	AutoResumeGrant(ctx context.Context, sessionID string) (bool, error)
	SetAutoResumeGrant(ctx context.Context, sessionID string, on bool) error
	TakeAutoResume(ctx context.Context, sessionID, workerID, day string, limit int) (int, bool, error)
}

var autoResume struct {
	sync.RWMutex
	enabled bool
	perDay  int
}

// autoResumeNow is the clock of the daily count (a variable for tests).
var autoResumeNow = time.Now

// SetAutoResume applies the auto_resume_workers settings (perDay <= 0 = default).
func SetAutoResume(enabled bool, perDay int) {
	if perDay <= 0 {
		perDay = DefaultAutoResumePerDay
	}
	autoResume.Lock()
	autoResume.enabled, autoResume.perDay = enabled, perDay
	autoResume.Unlock()
}

// SetAutoResumeStore gives the conversation's loop its grant store.
func (l *Loop) SetAutoResumeStore(store AutoResumeStore) {
	if l != nil {
		l.autoResumeStore = store
	}
}

// AutoResumeSettings returns the setting and the per-worker daily cap.
func AutoResumeSettings() (enabled bool, perDay int) {
	autoResume.RLock()
	defer autoResume.RUnlock()
	perDay = autoResume.perDay
	if perDay <= 0 {
		perDay = DefaultAutoResumePerDay
	}
	return autoResume.enabled, perDay
}

var (
	autoResumeTransientRe = regexp.MustCompile(`(?i)\bhttp (5\d\d|429)\b|overloaded|temporarily unavailable|service unavailable|bad gateway|gateway time-?out|rate.?limit|try again later|server_error|internal server error`)
)

// autoResumeReason classifies why a worker stopped, for an automatic resume:
// "" when it may not be resumed automatically.
func autoResumeReason(status, lastError string) string {
	switch status {
	case WorkerStatusInterrupted:
		if strings.Contains(strings.ToLower(lastError), "network stop") {
			return "network"
		}
		return "restart"
	case "failed":
	default:
		return "" // stopped by the user or task_stop, finished, running
	}
	low := strings.ToLower(lastError)
	switch {
	case isUsageLimitText(lastError):
		return "usage limit"
	case strings.Contains(low, "network stop"):
		return "network"
	case strings.Contains(low, "no progress for"):
		return "watchdog"
	case strings.Contains(low, "stopped by request"):
		return ""
	case autoResumeTransientRe.MatchString(lastError):
		return "provider error"
	}
	// A cut stream or connection (HTTP/2 INTERNAL_ERROR, GOAWAY, reset) is
	// a transport stop, the same as a network error (worker_end_cause.go).
	if workerEndCauseFromText(status, lastError) == EndCauseConnection {
		return "network"
	}
	for _, marker := range networkDropMarkers {
		if strings.Contains(low, marker) {
			return "network"
		}
	}
	return ""
}

// autoResumeGranted reports whether this conversation's automatic turns may
// resume workers (the setting and the conversation's grant are both on).
func (l *Loop) autoResumeGranted() bool {
	if enabled, _ := AutoResumeSettings(); !enabled {
		return false
	}
	store, sid := l.autoResumeStore, sessionIDOf(l)
	if store == nil || sid == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	on, err := store.AutoResumeGrant(ctx, sid)
	return err == nil && on
}

// autoResumeRefusal decides an automatic turn's resume of target: "" allows
// it (and records it), otherwise the refusal text. handled is false when the
// grant does not apply at all (the usual refusal follows).
func (l *Loop) autoResumeRefusal(target, status, lastError string) (refusal string, handled bool) {
	if workerPaused(status) || !l.autoResumeGranted() {
		// A step-limit pause has its own rule (interrupted_resume.go).
		return "", false
	}
	reason := autoResumeReason(status, lastError)
	if reason == "" {
		if status == "stopped" {
			return fmt.Sprintf("refused: %s was stopped on request; automatic resume never restarts a worker the user stopped. Report it and let the user decide.", target), true
		}
		// Not covered by the grant: the general rule for workers that ended
		// with an error decides (failed_resume.go).
		return "", false
	}
	_, perDay := AutoResumeSettings()
	store, now := l.autoResumeStore, autoResumeNow()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	count, ok, err := store.TakeAutoResume(ctx, sessionIDOf(l), target, now.Format("2006-01-02"), perDay)
	if err != nil {
		return fmt.Sprintf("refused: the automatic resume of %s could not be recorded (%v); let the user resume it.", target, err), true
	}
	if !ok {
		return fmt.Sprintf("refused: %s was already resumed automatically %d times today (limit %d per worker per day); report it and let the user decide.", target, count, perDay), true
	}
	text := fmt.Sprintf("auto-resume: %s resumed automatically (stopped by %s), %d/%d today", target, reason, count, perDay)
	log.Printf("%s (session %s)", text, sessionIDOf(l))
	l.persistNotify(text)
	return "", true
}

// autoResumeWakeHint tells an automatic turn of a granted conversation what
// it may resume.
func autoResumeWakeHint() string {
	_, perDay := AutoResumeSettings()
	return fmt.Sprintf(" The user granted automatic resumes in this conversation: workers that stopped on a usage limit, a network error, "+
		"the no-progress watchdog, an app restart or a transient provider error may be resumed with send_message (at most %d times per worker per day); "+
		"never workers the user stopped, never genuine task failures.", perDay)
}

// AutoResumeTool lets the coordinator switch the conversation's grant on (or
// off) when the user asks for it. Automatic turns are refused before it runs
// (status_turn.go); the setting must allow it.
type AutoResumeTool struct {
	Parent *Loop
}

func NewAutoResumeTool(a *AgentTool) *AutoResumeTool {
	if a == nil {
		return &AutoResumeTool{}
	}
	return &AutoResumeTool{Parent: a.ParentLoop}
}

func (t *AutoResumeTool) Spec() tools.Tool {
	return tools.Tool{
		Name: "worker_auto_resume",
		Description: "Turn automatic worker resume on or off for this conversation, only when the user asks for it in their message. " +
			"When on, automatic turns may resume workers stopped by a usage limit, network error, no-progress watchdog, restart or transient provider error.",
		Schema: `{
  "type": "object",
  "required": ["enable"],
  "properties": {
    "enable": {"type": "boolean", "description": "true grants automatic resumes in this conversation, false revokes the grant."}
  }
}`,
		Fn: t.execute,
	}
}

func (t *AutoResumeTool) execute(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
	var args struct {
		Enable *bool `json:"enable"`
	}
	if json.Unmarshal(raw, &args) != nil || args.Enable == nil {
		return tools.Result{Err: fmt.Errorf("worker_auto_resume: enable (true or false) is required")}, nil
	}
	if t.Parent != nil && t.Parent.wakeTurnForRun {
		return tools.Result{Err: fmt.Errorf("worker_auto_resume: refused in an automatic turn; only the user can grant automatic resumes")}, nil
	}
	enabled, perDay := AutoResumeSettings()
	if *args.Enable && !enabled {
		return tools.Result{Err: fmt.Errorf("worker_auto_resume: the setting \"Automatyczne wznawianie workerów\" (auto_resume_workers) is off; the user turns it on in Settings first")}, nil
	}
	var store AutoResumeStore
	if t.Parent != nil {
		store = t.Parent.autoResumeStore
	}
	sid := sessionIDOf(t.Parent)
	if store == nil || sid == "" {
		return tools.Result{Err: fmt.Errorf("worker_auto_resume: no saved conversation to grant it for")}, nil
	}
	if err := store.SetAutoResumeGrant(ctx, sid, *args.Enable); err != nil {
		return tools.Result{Err: fmt.Errorf("worker_auto_resume: %w", err)}, nil
	}
	if !*args.Enable {
		return tools.Result{Text: "Automatic worker resume is off for this conversation."}, nil
	}
	return tools.Result{Text: fmt.Sprintf("Automatic worker resume is on for this conversation (at most %d per worker per day; never workers the user stopped). The user can revoke it in the worker panel.", perDay)}, nil
}
