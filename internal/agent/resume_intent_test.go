package agent

import (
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

func TestUserTurnResumesWhatTheMessageRefersTo(t *testing.T) {
	all := []string{"worker-374", "worker-377", "worker-378", "worker-379", "worker-380"}
	for _, tc := range []struct {
		name, prompt string
		want         []string
	}{
		{"reported sentence", "możesz je wznowić a ogólnie da się to poscalać i potem pousuwać bo te 200 gb z kądź tam jest przecież nie?", all},
		{"polite question", "możesz je wznowić?", all},
		{"conditional politeness", "mógłbyś wznowić te workery", all},
		{"tag question", "wznów je, ok?", all},
		{"English question", "can you resume them?", all},
		{"earlier limit sentence", "dobra możesz wznowić ponownie tam te modele skończył mi się użycie skończyło się teraz jest git", all},
		{"negation", "nie wznawiaj ich", nil},
		{"negation English", "don't resume them yet", nil},
		{"leave them", "zostaw je na razie", nil},
		{"one bare number", "wznów 377", []string{"worker-377"}},
		{"named list", "wznów worker-374, 379 i 380", []string{"worker-374", "worker-379", "worker-380"}},
		{"all but one", "wznów je, ale nie 378", []string{"worker-374", "worker-377", "worker-379", "worker-380"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resumed(t, tc.prompt, reportedFive())
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("%q resumed %v, want %v", tc.prompt, got, tc.want)
			}
		})
	}
}

// A worker the user stopped is resumed only when named; the refusal tells
// the coordinator to ask.
func TestUserStoppedWorkerMustBeNamed(t *testing.T) {
	workers := map[string][2]string{
		"worker-1": {"failed", usageLimitError},
		"worker-4": {"stopped", "worker worker-4 stopped by request: context canceled"},
	}
	if got := resumed(t, "wznów je", workers); strings.Join(got, ",") != "worker-1" {
		t.Fatalf("general resume = %v, want only worker-1", got)
	}
	if got := resumed(t, "wznów też worker-4", workers); strings.Join(got, ",") != "worker-4" {
		t.Fatalf("named stopped worker = %v, want worker-4", got)
	}
	r := resumeLoop("wznów je", workers).wakeResumeRefusal(llm.ToolCall{Name: "send_message", Arguments: `{"to":"worker-4","message":"continue"}`})
	if !strings.Contains(r, "stopped on request") || !strings.Contains(r, "ask the user") {
		t.Fatalf("refusal = %q", r)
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
}

// The "Resume all (N)" button's message names the workers in every UI
// language, so the gate accepts it.
func TestResumeAllButtonPromptIsAccepted(t *testing.T) {
	workers := map[string][2]string{
		"worker-7": {"failed", "connection reset"},
		"worker-8": {WorkerStatusInterrupted, ""},
	}
	for lang, prompt := range map[string]string{
		"pl": "Wznów worker-7, worker-8 przez send_message i kontynuuj ich zadania od miejsca przerwania; ich zapisane rozmowy zostaną przywrócone.",
		"en": "Resume worker-7, worker-8 with send_message and continue their tasks from where they stopped; their saved conversations are restored.",
		"de": "Setze worker-7, worker-8 mit send_message fort und führe ihre Aufgaben dort weiter, wo sie angehalten haben.",
		"tr": "worker-7, worker-8 ajanlarını send_message ile sürdür ve görevlerine kaldıkları yerden devam et.",
	} {
		if got := resumed(t, prompt, workers); strings.Join(got, ",") != "worker-7,worker-8" {
			t.Errorf("%s button prompt resumed %v", lang, got)
		}
	}
}

// The 1.0.46 report: the user mentioned finished workers, then wrote
// "możesz wznowić innych agentów"; the gate read the mentioned numbers as the
// only workers to resume and refused worker-526, which a shutdown had
// interrupted. Only a list of numbers in a resume request narrows it.
func TestUserTurnGeneralAndNamedResumePhrasings(t *testing.T) {
	interrupted := [2]string{WorkerStatusInterrupted, "runner ended without a final report (app closed or crashed); resume to continue"}
	workers := map[string][2]string{
		"worker-526": interrupted, "worker-537": interrupted, "worker-565": interrupted,
		"worker-577": interrupted, "worker-578": interrupted,
		// A long conversation: small numbers are workers too (finished
		// ones; a follow-up to them is not gated, so they are not listed).
		"worker-1": {"done", ""}, "worker-2": {"done", ""}, "worker-46": {"done", ""},
	}
	all := []string{"worker-526", "worker-537", "worker-565", "worker-577", "worker-578"}
	for _, tc := range []struct {
		name, prompt string
		want         []string
	}{
		// General requests: every waiting worker.
		{"pl general", "wznów agentów", all},
		{"pl others", "możesz wznowić innych agentów", all},
		{"pl continue all", "kontynuuj wszystkich", all},
		{"pl the rest", "wznów pozostałych", all},
		{"en others", "resume the others", all},
		{"en all", "continue all workers", all},
		{"reported message", "worker 578 i 577 już skończyły, zaktualizowałem do 1.0.46 po 2 minutach. możesz wznowić innych agentów", all},
		{"numbers outside the request", "577 skończył. wznów je", all},
		{"pl others after an earlier list", "wznów 577 i 578. potem możesz wznowić pozostałych", all},
		// Specific numbers narrow it.
		{"pl numbers", "wznów 577 i 578", []string{"worker-577", "worker-578"}},
		{"pl worker names", "wznów workera 526", []string{"worker-526"}},
		{"en numbers", "resume worker-565 and worker-537", []string{"worker-537", "worker-565"}},
		{"pl list over clauses", "wznów 577, 578 i 526", []string{"worker-526", "worker-577", "worker-578"}},
		// Mixed: a list plus "the others" means all; "except" leaves one out.
		{"pl mixed others", "wznów 577 i innych", all},
		{"en mixed rest", "resume 577 and the rest", all},
		{"pl all but one", "wznów wszystkich oprócz 537", []string{"worker-526", "worker-565", "worker-577", "worker-578"}},
		{"en all but one", "resume all except 537", []string{"worker-526", "worker-565", "worker-577", "worker-578"}},
		{"pl others but one", "wznów pozostałych, ale nie 526", []string{"worker-537", "worker-565", "worker-577", "worker-578"}},
		// A negation still stops it.
		{"pl negation", "nie wznawiaj innych", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, id := range resumed(t, tc.prompt, workers) {
				if workers[id][0] != "done" {
					got = append(got, id)
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("%q resumed %v, want %v", tc.prompt, got, tc.want)
			}
		})
	}
	r := resumeLoop("wznów 577 i 578", workers).wakeResumeRefusal(llm.ToolCall{Name: "send_message", Arguments: `{"to":"worker-526","message":"continue"}`})
	if !strings.Contains(r, "only the workers they named (worker-577, worker-578)") || !strings.Contains(r, "ask") {
		t.Fatalf("refusal = %q", r)
	}
}
