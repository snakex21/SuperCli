package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"supercli/internal/account/authnet"
	"supercli/internal/llm"
	"supercli/internal/system/config"
)

// The exact error worker-612 was saved with after its stream was cut.
const worker612Error = "sse: stream error: stream ID 977; INTERNAL_ERROR; received from peer"

func fixedResumeDay(t *testing.T, day time.Time) *time.Time {
	t.Helper()
	old := autoResumeNow
	autoResumeNow = func() time.Time { return day }
	t.Cleanup(func() { autoResumeNow = old })
	return &day
}

// The reported case: in an automatic turn (no user message), worker-612
// ended "failed" because the server cut its stream. The gate answered
// "refused: ... ended with a failure of its task; an automatic turn does not
// retry it". The stream error is external, so the automatic turn resumes it,
// and the resume is announced with the reason.
func TestWorker612StreamCutIsResumedInAutomaticTurn(t *testing.T) {
	fixedResumeDay(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local))
	l, _, _ := autoResumeLoop(t, map[string][2]string{"worker-612": {"failed", worker612Error}})
	ext := make(chan Event, 8)
	l.SetExternalSink(ext)
	r := l.wakeResumeRefusal(resumeCall("worker-612"))
	if r != "" {
		t.Fatalf("worker-612 (stream cut, INTERNAL_ERROR) refused in an automatic turn: %q", r)
	}
	if got := workerEndCauseFromText("failed", worker612Error); got != EndCauseConnection {
		t.Fatalf("end cause of %q = %q, want %q", worker612Error, got, EndCauseConnection)
	}
	notice := ""
	for len(ext) > 0 {
		if n, ok := (<-ext).(NoticeEvent); ok {
			notice = n.Text
		}
	}
	if !strings.Contains(notice, "auto-resume: worker-612 resumed by the coordinator after it ended because the connection to the model broke") ||
		strings.Contains(notice, "task failed") {
		t.Fatalf("notice = %q", notice)
	}
}

// The other transport and server errors are external too, whether saved as
// text or classified from the typed error when the run ended.
func TestWorkerEndCauseTellsExternalFromTaskFailure(t *testing.T) {
	texts := map[string]string{
		worker612Error: EndCauseConnection,
		"sse: stream error: stream ID 387; INTERNAL_ERROR; received from peer (HTTP 400)":          EndCauseConnection,
		"http2: server sent GOAWAY and closed the connection; LastStreamID=3":                      EndCauseConnection,
		"read tcp 10.0.0.2:5000->1.2.3.4:443: wsarecv: An existing connection was forcibly closed": EndCauseConnection,
		"sse: unexpected EOF":        EndCauseConnection,
		"http 503: overloaded_error": EndCauseProvider,
		"http 502: bad gateway":      EndCauseProvider,
		"network stop: no connection to the model for 10m0s (dial tcp: no such host); the work is kept and can be resumed":                                              EndCauseNetwork,
		"Claude: no network connection; the login could not be renewed and is retried when the connection is back (dial tcp: lookup platform.claude.com: no such host)": EndCauseAuth,
		usageLimitError:              EndCauseUsageLimit,
		"tests failed: 3 assertions": EndCauseTask,
		`http 404: {"type":"error","error":{"type":"not_found_error","message":"model: x"}}`: EndCauseTask,
	}
	for text, want := range texts {
		if got := workerEndCauseFromText("failed", text); got != want {
			t.Errorf("saved %q: cause %q, want %q", text, got, want)
		}
	}
	if got := workerEndCauseFromText("stopped", "worker worker-3 stopped by request"); got != EndCauseStopped {
		t.Errorf("stopped: %q", got)
	}

	dns := &net.DNSError{Err: "no such host", Name: "platform.claude.com", IsNotFound: true}
	typed := map[string]struct {
		err  error
		want string
	}{
		"stream cut":    {&llm.StreamTransportError{Op: "sse", Err: errors.New("stream error: stream ID 977; INTERNAL_ERROR; received from peer")}, EndCauseConnection},
		"eof":           {fmt.Errorf("sse: %w", io.ErrUnexpectedEOF), EndCauseConnection},
		"server 503":    {&llm.HTTPResponseError{Status: 503, Body: "overloaded"}, EndCauseProvider},
		"bad request":   {&llm.HTTPResponseError{Status: 400, Body: "invalid tool schema"}, EndCauseTask},
		"network stop":  {&NetworkStopError{Waited: 10 * time.Minute, Cause: dns}, EndCauseNetwork},
		"token offline": {authnet.FromTransport(context.Background(), "Claude", "the login could not be renewed", dns), EndCauseAuth},
		"task error":    {errors.New("go test ./...: 3 failures"), EndCauseTask},
	}
	for name, c := range typed {
		if got := classifyWorkerEnd(c.err); got != c.want {
			t.Errorf("%s (%v): cause %q, want %q", name, c.err, got, c.want)
		}
	}
	for _, cause := range []string{EndCauseConnection, EndCauseNetwork, EndCauseProvider, EndCauseAuth, EndCauseRestart} {
		if !endCauseExternal(cause) || !strings.Contains(endCauseText(cause), "not the task") {
			t.Errorf("%s is not reported as external", cause)
		}
	}
	if endCauseExternal(EndCauseTask) || strings.Contains(endCauseText(EndCauseTask), "external") {
		t.Error("a task failure reported as external")
	}
}

// No flat refusal: the coordinator decides, and the only rule left is the
// daily cap auto_resume_failed_per_day (a setting). At the cap the refusal
// carries the facts: why the worker ended, the count, the limit, the setting
// and the last error. A task failure is counted the same way.
func TestFailedResumeDailyCapGivesFactsAndIsConfigurable(t *testing.T) {
	day := fixedResumeDay(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local))
	l, _, _ := autoResumeLoop(t, map[string][2]string{
		"worker-612": {"failed", worker612Error},
		"worker-5":   {"failed", "tests failed: 3 assertions"},
	})
	for i := 1; i <= config.DefaultAutoResumeFailedDay; i++ {
		if r := l.wakeResumeRefusal(resumeCall("worker-612")); r != "" {
			t.Fatalf("automatic resume %d refused: %q", i, r)
		}
	}
	r := l.wakeResumeRefusal(resumeCall("worker-612"))
	for _, want := range []string{"worker-612 ended because the connection to the model broke", "already resumed it 2 times today",
		"limit 2 per worker per day", "auto_resume_failed_per_day", "INTERNAL_ERROR"} {
		if !strings.Contains(r, want) {
			t.Fatalf("refusal at the cap lacks %q: %q", want, r)
		}
	}
	// A task failure: resumable on the coordinator's decision, with its
	// cause named, within the same cap.
	if r := l.wakeResumeRefusal(resumeCall("worker-5")); r != "" {
		t.Fatalf("a task failure refused flatly: %q", r)
	}
	// The cap is a setting.
	withLimits(t, config.TomlConfig{AutoResumeFailedPerDay: 3})
	if r := l.wakeResumeRefusal(resumeCall("worker-612")); r != "" {
		t.Fatalf("third resume with auto_resume_failed_per_day = 3: %q", r)
	}
	// A new day starts a new count.
	*day = day.Add(24 * time.Hour)
	if r := l.wakeResumeRefusal(resumeCall("worker-612")); r != "" {
		t.Fatalf("next day: %q", r)
	}
	// The user's own stop is never undone by an automatic turn.
	stopped, _, _ := autoResumeLoop(t, map[string][2]string{"worker-9": {"stopped", "worker worker-9 stopped by request"}})
	if r := stopped.wakeResumeRefusal(resumeCall("worker-9")); !strings.Contains(r, "stopped by the user") {
		t.Fatalf("a user-stopped worker: %q", r)
	}
}

// A network that stays away must not loop: each network stop has its own
// text (the wait), so it is counted per day, not per interruption.
func TestNetworkStopResumesAreCountedPerDay(t *testing.T) {
	fixedResumeDay(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local))
	workers := map[string][2]string{"worker-2": {WorkerStatusInterrupted, "network stop: no connection to the model for 10m0s (dial tcp: no such host); the work is kept and can be resumed"}}
	l, _, _ := autoResumeLoop(t, workers)
	for i := 0; i < config.DefaultAutoResumeFailedDay; i++ {
		workers["worker-2"] = [2]string{WorkerStatusInterrupted, fmt.Sprintf("network stop: no connection to the model for 10m%02ds (dial tcp: no such host); the work is kept and can be resumed", i)}
		if r := l.wakeResumeRefusal(resumeCall("worker-2")); r != "" {
			t.Fatalf("network stop resume %d: %q", i+1, r)
		}
	}
	workers["worker-2"] = [2]string{WorkerStatusInterrupted, "network stop: no connection to the model for 10m59s (dial tcp: no such host); the work is kept and can be resumed"}
	if r := l.wakeResumeRefusal(resumeCall("worker-2")); !strings.Contains(r, "the network went away") || !strings.Contains(r, "auto_resume_failed_per_day") {
		t.Fatalf("a network that stays away was resumed without end: %q", r)
	}
}

// The automatic turn is told, for each worker that ended without finishing,
// why it ended and how many automatic resumes it has left today.
func TestWakeFactsTellWhyWorkersEndedAndResumesLeft(t *testing.T) {
	fixedResumeDay(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local))
	l, _, _ := autoResumeLoop(t, map[string][2]string{
		"worker-612": {"failed", worker612Error},
		"worker-5":   {"failed", "tests failed: 3 assertions"},
		"worker-3":   {"stopped", "worker worker-3 stopped by request"},
		"worker-4":   {"done", ""},
	})
	if r := l.wakeResumeRefusal(resumeCall("worker-612")); r != "" {
		t.Fatal(r)
	}
	facts := l.endedWorkersWakeFacts()
	for _, want := range []string{
		"worker-612 (failed): ended because the connection to the model broke (stream or transport error, external, not the task); automatic resumes today 1 of 2 (auto_resume_failed_per_day); last error: " + worker612Error,
		"worker-5 (failed): ended because its task failed",
		"automatic resumes today 0 of 2",
	} {
		if !strings.Contains(facts, want) {
			t.Fatalf("facts lack %q:\n%s", want, facts)
		}
	}
	if strings.Contains(facts, "worker-3") || strings.Contains(facts, "worker-4") {
		t.Fatalf("stopped or finished workers listed as ended with an error:\n%s", facts)
	}
}

// The live worker keeps the cause classified from its typed error; a resume
// clears it.
func TestWorkerEndCauseFromTypedErrorWinsOverText(t *testing.T) {
	w := &Worker{ID: "worker-1", Status: "failed", LastError: "provider: something odd", endCause: EndCauseConnection}
	l := &Loop{workerStatusSource: func() []Snapshot { return []Snapshot{w.Snapshot()} }}
	if got := l.workerEndCause("worker-1", "failed", "provider: something odd"); got != EndCauseConnection {
		t.Fatalf("cause = %q", got)
	}
	if got := workerEndCauseFromText("failed", "provider: something odd"); got != EndCauseTask {
		t.Fatalf("text-only cause = %q", got)
	}
}
