package tui

import (
	"strings"
	"testing"

	"supercli/internal/agent"
)

// A worker whose Codex model runs in fast mode carries ⚡ in the workers
// panel; a later run without fast mode drops it.
func TestWorkerPanelShowsFastMarker(t *testing.T) {
	m := New(Options{NoColor: true, Language: "pl"})
	m.width, m.height = 90, 28
	m.updateWorkerView(agent.WorkerProgressEvent{TaskID: "worker-1", Agent: "code", Kind: "started", Run: 1, Model: "gpt-x", Fast: true, Prompt: "zadanie"})
	m.updateWorkerView(agent.WorkerProgressEvent{TaskID: "worker-2", Agent: "code", Kind: "started", Run: 1, Model: "gpt-y", Prompt: "inne"})
	view := strings.Join(m.workerPanelLines(), "\n")
	if !strings.Contains(view, "Agent pomocniczy 1 ⚡ · code") || strings.Contains(view, "Agent pomocniczy 2 ⚡") {
		t.Fatalf("fast marker: %s", view)
	}
	m.updateWorkerView(agent.WorkerProgressEvent{TaskID: "worker-1", Agent: "code", Kind: "started", Run: 2, Model: "gpt-x", Prompt: "dalej"})
	if view := strings.Join(m.workerPanelLines(), "\n"); strings.Contains(view, "⚡") {
		t.Fatalf("marker kept after fast mode went off: %s", view)
	}
}
