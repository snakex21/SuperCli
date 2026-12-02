package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"supercli/internal/agent"
)

// A worker's background command shows on its panel line with its runtime and
// usual time, and disappears when the set is empty or the worker finishes.
func TestWorkerPanelShowsBackgroundCommands(t *testing.T) {
	m := New(Options{NoColor: true, Language: "pl"})
	m.width, m.height = 160, 40
	m.updateWorkerView(agent.WorkerProgressEvent{TaskID: "worker-565", Agent: "code", Kind: "started", Prompt: "zbuduj"})
	started := time.Now().Add(-(12*time.Minute + 30*time.Second)).UnixMilli()
	m.updateWorkerView(agent.WorkerProgressEvent{TaskID: "worker-565", Kind: "bg_commands",
		Output: fmt.Sprintf(`[{"id":"bgcmd-1-a","pattern":"check.py gui-build","command":"python check.py gui-build","started_ms":%d,"usual_ms":840000,"runs":9}]`, started)})
	view := strings.Join(m.workerPanelLines(), "\n")
	if !strings.Contains(view, "⧗ check.py gui-build 12:3") || !strings.Contains(view, "(zwykle ~14 min)") {
		t.Fatalf("panel: %s", view)
	}
	m.updateWorkerView(agent.WorkerProgressEvent{TaskID: "worker-565", Kind: "bg_commands", Output: `[]`})
	if strings.Contains(strings.Join(m.workerPanelLines(), "\n"), "⧗") {
		t.Fatal("an ended command stayed on the panel")
	}
}
