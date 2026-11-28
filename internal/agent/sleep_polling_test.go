package agent

import (
	"strings"
	"testing"

	"supercli/internal/llm"
)

func TestSleepPollingFlaggedAsALoop(t *testing.T) {
	l := &Loop{}
	sleep := func(args string) []llm.ToolCall { return []llm.ToolCall{{Name: "ctx_execute", Arguments: args}} }
	for _, args := range []string{
		`{"command":["powershell","-Command","Start-Sleep -Seconds 60"]}`,
		`{"command":["python","-c","import time; time.sleep(30)"]}`,
		`{"command":["sleep","45"]}`,
	} {
		if !sleepCommandRe.MatchString(args) {
			t.Fatalf("not seen as a sleep: %s", args)
		}
	}
	if sleepCommandRe.MatchString(`{"command":["zig","build","test"]}`) {
		t.Fatal("a build seen as a sleep")
	}
	var warnings int
	for i := 0; i < 5; i++ {
		if l.noteSleepPolling(sleep(`{"command":["sleep","60"]}`)) != "" {
			warnings++
			if i != sleepPollStreak-1 {
				t.Fatalf("warned at step %d", i+1)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("warnings = %d, want one per streak", warnings)
	}
	// Real work ends the streak; a new streak warns again.
	l.noteSleepPolling([]llm.ToolCall{{Name: "read_lines", Arguments: `{"file":"build.log"}`}})
	for i := 0; i < sleepPollStreak; i++ {
		if w := l.noteSleepPolling(sleep(`{"command":["powershell","Start-Sleep","30"]}`)); (w != "") != (i == sleepPollStreak-1) {
			t.Fatalf("second streak step %d: %q", i+1, w)
		}
	}
	// A sleep together with other work is not polling.
	l.sleepPollSteps = 0
	mixed := append(sleep(`{"command":["sleep","5"]}`), llm.ToolCall{Name: "ctx_execute", Arguments: `{"command":["zig","build"]}`})
	for i := 0; i < 4; i++ {
		if l.noteSleepPolling(mixed) != "" {
			t.Fatal("mixed steps flagged")
		}
	}
}

// The worker report carries one disk line: what the run took and what is left.
func TestWorkerReportDiskLine(t *testing.T) {
	s := Snapshot{ID: "worker-1", Agent: "code", Status: "done", DiskFree: 12 << 30, DiskUsed: 4 << 30}
	if got := workerSummaryFromSnapshot(s); !strings.Contains(got, "disk: free 12.0 GiB, this run used 4.0 GiB") {
		t.Fatalf("summary = %q", got)
	}
	s.DiskUsed = -(300 << 20)
	if got := workerSummaryFromSnapshot(s); !strings.Contains(got, "this run freed 0.3 GiB") {
		t.Fatalf("summary = %q", got)
	}
	s.DiskFree = 0
	if got := workerSummaryFromSnapshot(s); strings.Contains(got, "disk") {
		t.Fatalf("unknown disk shown: %q", got)
	}
}
