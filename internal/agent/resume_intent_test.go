package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"supercli/internal/llm"
)

// resumeLoop is a user-turn loop with the given workers (id -> status, error).
func resumeLoop(prompt string, workers map[string][2]string) *Loop {
	l := &Loop{userPromptForRun: prompt}
	l.workerStatusSource = func() []Snapshot {
		var out []Snapshot
		for id, s := range workers {
			out = append(out, Snapshot{ID: id, Status: s[0], LastError: s[1]})
		}
		return out
	}
	return l
}

// resumed returns the workers a turn with prompt may resume, sorted.
func resumed(t *testing.T, prompt string, workers map[string][2]string) []string {
	t.Helper()
	l := resumeLoop(prompt, workers)
	var out []string
	for id := range workers {
		tc := llm.ToolCall{Name: "send_message", Arguments: fmt.Sprintf(`{"to":%q,"message":"continue"}`, id)}
		if l.wakeResumeRefusal(tc) == "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

const usageLimitError = "anthropic: usage limit reached (HTTP 429): usage_limit_error"

// The reported session: three workers interrupted by a restart and two that
// failed on a model-not-found error, all listed by the coordinator as waiting.
func reportedFive() map[string][2]string {
	interrupted := [2]string{WorkerStatusInterrupted, "runner ended without a final report (app closed or crashed); resume to continue"}
	notFound := [2]string{"failed", `http 404: {"type":"error","error":{"type":"not_found_error","message":"model: ja/google/gemini-4-neon"}}`}
	return map[string][2]string{"worker-374": interrupted, "worker-377": notFound, "worker-378": notFound, "worker-379": interrupted, "worker-380": interrupted}
}

// 1.0.48: in a user turn the coordinator decides which workers to resume.
// The code no longer reads the message: whatever its wording (general, a list
// of numbers that leaves this worker out, even a negation the model may have
// read in context), a resume of any waiting worker - interrupted, failed,
// stopped by the user or finished - is not refused by the gate.
func TestUserTurnResumesAnyWorkerTheCoordinatorPicks(t *testing.T) {
	workers := map[string][2]string{
		"worker-526": {WorkerStatusInterrupted, "runner ended without a final report (app closed or crashed); resume to continue"},
		"worker-537": {"failed", usageLimitError},
		"worker-565": {"failed", "tests fail"},
		"worker-577": {"stopped", "worker worker-577 stopped by request: context canceled"},
		"worker-578": {"done", ""},
	}
	all := []string{"worker-526", "worker-537", "worker-565", "worker-577", "worker-578"}
	for _, prompt := range []string{
		"możesz wznowić innych agentów",
		"worker 578 i 577 już skończyły, zaktualizowałem do 1.0.46 po 2 minutach. możesz wznowić innych agentów",
		"wznów 577 i 578",
		"wznów wszystkich oprócz 537",
		"nie wznawiaj innych",
		"resume the rest",
		"ok",
	} {
		if got := resumed(t, prompt, workers); strings.Join(got, ",") != strings.Join(all, ",") {
			t.Errorf("%q resumed %v, want every worker %v", prompt, got, all)
		}
	}
	// A steer to a stopped worker continues it: the same freedom applies.
	l := resumeLoop("popraw to", workers)
	if r := l.wakeResumeRefusal(llm.ToolCall{Name: "send_message", Arguments: `{"to":"worker-577","message":"fix","mode":"steer"}`}); r != "" {
		t.Fatalf("user-turn steer of a stopped worker refused: %q", r)
	}
}

// Automatic and wake turns never resume a worker that failed; one that was
// interrupted from outside (app or PC stopped while it worked) continues the
// work the user ordered (interrupted_resume.go).
func TestAutomaticTurnNeverResumes(t *testing.T) {
	l := resumeLoop("wznów je", reportedFive())
	l.wakeTurnForRun = true
	for id, state := range reportedFive() {
		r := l.wakeResumeRefusal(llm.ToolCall{Name: "send_message", Arguments: fmt.Sprintf(`{"to":%q,"message":"continue"}`, id)})
		if interruptedExternally(state[0], state[1]) {
			if r != "" {
				t.Fatalf("automatic turn refused the interrupted %s: %q", id, r)
			}
			continue
		}
		if !strings.Contains(r, "automatic turn") {
			t.Fatalf("automatic turn resumed %s: %q", id, r)
		}
	}
	// A worker the user stopped stays stopped in an automatic turn.
	stopped := resumeLoop("", map[string][2]string{"worker-4": {"stopped", "worker worker-4 stopped by request: context canceled"}})
	stopped.wakeTurnForRun = true
	if r := stopped.wakeResumeRefusal(llm.ToolCall{Name: "send_message", Arguments: `{"to":"worker-4","message":"continue"}`}); !strings.Contains(r, "stopped by the user") {
		t.Fatalf("automatic turn resumed a user-stopped worker: %q", r)
	}
}

// The "Resume all (N)" button's message resumes every listed worker.
func TestResumeAllButtonPromptIsAccepted(t *testing.T) {
	workers := map[string][2]string{
		"worker-7": {"failed", "connection reset"},
		"worker-8": {WorkerStatusInterrupted, ""},
	}
	for lang, prompt := range map[string]string{
		"pl": "Wznów worker-7, worker-8 przez send_message i kontynuuj ich zadania od miejsca przerwania; ich zapisane rozmowy zostaną przywrócone.",
		"en": "Resume worker-7, worker-8 with send_message and continue their tasks from where they stopped; their saved conversations are restored.",
	} {
		if got := resumed(t, prompt, workers); strings.Join(got, ",") != "worker-7,worker-8" {
			t.Errorf("%s button prompt resumed %v", lang, got)
		}
	}
}

// A busy worker is still refused in a user turn: the gate lets the call
// through, send_message refuses a follow-up while the worker's task runs.
func TestUserTurnResumeOfBusyWorkerIsRefused(t *testing.T) {
	reg, w := definiteStateWorker(t, newMemWorkerStore(), makeScriptedProvider("REPORT_OK"))
	l := resumeLoop("wznów wszystkich", map[string][2]string{w.ID: {"running", ""}})
	call := fmt.Sprintf(`{"to":%q,"message":"continue"}`, w.ID)
	if r := l.wakeResumeRefusal(llm.ToolCall{Name: "send_message", Arguments: call}); r != "" {
		t.Fatalf("gate refused a user-turn follow-up: %q", r)
	}
	out, err := (&SendMessageTool{Workers: reg}).execute(context.Background(), json.RawMessage(call))
	if err != nil || out.Err == nil || !strings.Contains(out.Err.Error(), "already running") {
		t.Fatalf("follow-up to a busy worker = %v / %v, want the busy refusal", err, out.Err)
	}
}
