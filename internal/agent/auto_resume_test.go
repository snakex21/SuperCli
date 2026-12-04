package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/storage/session"
)

// autoResumeLoop is an automatic-turn loop of a saved conversation whose
// workers have the given (status, last error).
func autoResumeLoop(t *testing.T, workers map[string][2]string) (*Loop, *session.Store, string) {
	t.Helper()
	store, err := session.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	sess, err := store.Create("fixture", "fixture", "auto resume")
	if err != nil {
		t.Fatal(err)
	}
	l := resumeLoop("", workers)
	l.writer = session.NewWriter(store, sess.ID)
	l.SetAutoResumeStore(store)
	l.wakeTurnForRun = true
	return l, store, sess.ID
}

func resumeCall(id string) llm.ToolCall {
	return llm.ToolCall{Name: "send_message", Arguments: fmt.Sprintf(`{"to":%q,"message":"continue"}`, id)}
}

func withAutoResumeSetting(t *testing.T, on bool, perDay int) {
	t.Helper()
	oldOn, oldPer := AutoResumeSettings()
	SetAutoResume(on, perDay)
	t.Cleanup(func() { SetAutoResume(oldOn, oldPer) })
}

var autoResumeWorkers = map[string][2]string{
	"worker-1": {"failed", usageLimitError},
	"worker-2": {WorkerStatusInterrupted, "network stop: no connection to the model for 10m0s (dial tcp: no such host); the work is kept and can be resumed"},
	"worker-3": {"stopped", "worker worker-3 stopped by request"},
	"worker-4": {"failed", "SuperCli stopped this worker: no progress for 30 min (no model reply, no finished tool call, no output or CPU from its commands)."},
	"worker-5": {"failed", "tests failed: 3 assertions"},
	"worker-6": {WorkerStatusInterrupted, "interrupted: the app restarted"},
	"worker-7": {"failed", "http 503: overloaded_error"},
}

// The grant is off by default: its own path (auto_resume_per_day) is not
// used. A worker that ended with an error is then the coordinator's decision
// on the facts, within auto_resume_failed_per_day (failed_resume.go); a
// worker the user stopped is never restarted by an automatic turn.
func TestAutoResumeOffByDefault(t *testing.T) {
	if on, perDay := AutoResumeSettings(); on || perDay != DefaultAutoResumePerDay {
		t.Fatalf("default setting = %v/%d", on, perDay)
	}
	l, store, sid := autoResumeLoop(t, autoResumeWorkers)
	ext := make(chan Event, 32)
	l.SetExternalSink(ext)
	for id := range autoResumeWorkers {
		r := l.wakeResumeRefusal(resumeCall(id))
		if id == "worker-3" {
			if !strings.Contains(r, "stopped by the user") {
				t.Fatalf("a user-stopped worker: %q", r)
			}
			continue
		}
		if r != "" {
			t.Fatalf("%s ended without finishing and was refused instead of left to the coordinator: %q", id, r)
		}
	}
	for len(ext) > 0 {
		if n, ok := (<-ext).(NoticeEvent); ok && strings.Contains(n.Text, "resumed automatically (stopped by") {
			t.Fatalf("the grant's path was used without the setting: %q", n.Text)
		}
	}
	// A grant alone (setting off) changes nothing: the daily cap still holds.
	if err := store.SetAutoResumeGrant(context.Background(), sid, true); err != nil {
		t.Fatal(err)
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-1")); r != "" {
		t.Fatalf("second resume refused: %q", r)
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-1")); !strings.Contains(r, "auto_resume_failed_per_day") {
		t.Fatalf("third resume in a day: %q", r)
	}
}

// With the setting and the conversation's grant, limit, network, watchdog,
// restart and transient provider stops are resumed under the grant; a task
// failure is left to the general rule (the facts and a daily cap); user
// stops never are.
func TestAutoResumeResumesOnlyTransientStops(t *testing.T) {
	withAutoResumeSetting(t, true, 3)
	l, store, sid := autoResumeLoop(t, autoResumeWorkers)
	if err := store.SetAutoResumeGrant(context.Background(), sid, true); err != nil {
		t.Fatal(err)
	}
	var notices []string
	ext := make(chan Event, 16)
	l.SetExternalSink(ext)
	for _, id := range []string{"worker-1", "worker-2", "worker-4", "worker-6", "worker-7"} {
		if r := l.wakeResumeRefusal(resumeCall(id)); r != "" {
			t.Fatalf("%s not resumed: %q", id, r)
		}
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-3")); !strings.Contains(r, "stopped on request") {
		t.Fatalf("a user-stopped worker: %q", r)
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-5")); r != "" {
		t.Fatalf("a task failure was refused instead of left to the coordinator: %q", r)
	}
	for len(ext) > 0 {
		if n, ok := (<-ext).(NoticeEvent); ok {
			notices = append(notices, n.Text)
		}
	}
	if len(notices) != 6 || !strings.Contains(notices[0], "auto-resume: worker-1 resumed automatically (stopped by usage limit), 1/3 today") ||
		!strings.Contains(notices[5], "worker-5 resumed by the coordinator after it ended because its task failed") {
		t.Fatalf("notices = %q", notices)
	}
	if !strings.Contains(l.implementationHintForRun+autoResumeWakeHint(), "granted automatic resumes") {
		t.Fatal("no wake hint for a granted conversation")
	}
}

// At most N automatic resumes per worker per day: a worker that keeps
// failing on a limit cannot loop.
func TestAutoResumeDailyCapHolds(t *testing.T) {
	withAutoResumeSetting(t, true, 2)
	l, store, sid := autoResumeLoop(t, autoResumeWorkers)
	_ = store.SetAutoResumeGrant(context.Background(), sid, true)
	day := time.Date(2026, 11, 28, 10, 0, 0, 0, time.Local)
	old := autoResumeNow
	autoResumeNow = func() time.Time { return day }
	defer func() { autoResumeNow = old }()
	for i := 0; i < 2; i++ {
		if r := l.wakeResumeRefusal(resumeCall("worker-1")); r != "" {
			t.Fatalf("resume %d refused: %q", i+1, r)
		}
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-1")); !strings.Contains(r, "limit 2 per worker per day") {
		t.Fatalf("third resume the same day: %q", r)
	}
	if r := l.wakeResumeRefusal(resumeCall("worker-7")); r != "" {
		t.Fatalf("the cap is per worker: %q", r)
	}
	day = day.Add(24 * time.Hour)
	if r := l.wakeResumeRefusal(resumeCall("worker-1")); r != "" {
		t.Fatalf("a new day starts at zero: %q", r)
	}
}

// The grant can't be switched on from an automatic turn; in a user turn the
// tool needs the setting.
func TestAutoResumeGrantOnlyFromAUserTurn(t *testing.T) {
	l, store, sid := autoResumeLoop(t, autoResumeWorkers)
	call := llm.ToolCall{Name: "worker_auto_resume", Arguments: `{"enable":true}`}
	if r := l.wakeResumeRefusal(call); !strings.Contains(r, "only the user can grant") {
		t.Fatalf("automatic turn gate: %q", r)
	}
	tool := &AutoResumeTool{Parent: l}
	res, _ := tool.execute(context.Background(), json.RawMessage(`{"enable":true}`))
	if res.Err == nil {
		t.Fatal("the tool granted from an automatic turn")
	}
	l.wakeTurnForRun = false
	if r := l.wakeResumeRefusal(call); r != "" {
		t.Fatalf("user turn gate: %q", r)
	}
	res, _ = tool.execute(context.Background(), json.RawMessage(`{"enable":true}`))
	if res.Err == nil || !strings.Contains(res.Err.Error(), "setting") {
		t.Fatalf("granted with the setting off: %+v", res)
	}
	withAutoResumeSetting(t, true, 0)
	res, _ = tool.execute(context.Background(), json.RawMessage(`{"enable":true}`))
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if on, _ := store.AutoResumeGrant(context.Background(), sid); !on {
		t.Fatal("grant not saved")
	}
	res, _ = tool.execute(context.Background(), json.RawMessage(`{"enable":false}`))
	if on, _ := store.AutoResumeGrant(context.Background(), sid); on || res.Err != nil {
		t.Fatal("grant not revoked")
	}
}
