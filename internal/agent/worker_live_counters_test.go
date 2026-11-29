package agent

import "testing"

// A running worker reports the steps and tokens of its current run, not 0
// until it finishes; the totals do not double count when the run ends.
func TestWorkerSnapshotIncludesRunInProgress(t *testing.T) {
	w := &Worker{ID: "worker-1", Status: "running", TokensIn: 100, TokensOut: 10, Steps: 2}
	w.setState(func(w *Worker) { w.runTokensIn, w.runTokensOut, w.runSteps = 3000, 600, 4 })
	s := w.Snapshot()
	if s.Steps != 6 || s.TokensIn != 3100 || s.TokensOut != 610 {
		t.Fatalf("live snapshot: steps=%d in=%d out=%d", s.Steps, s.TokensIn, s.TokensOut)
	}
	// The run ends: its totals move into the worker's counters once.
	w.setState(func(w *Worker) {
		w.runTokensIn, w.runTokensOut, w.runSteps = 0, 0, 0
		w.TokensIn += 3000
		w.TokensOut += 600
		w.Steps += 4
		w.Status = "done"
	})
	s = w.Snapshot()
	if s.Steps != 6 || s.TokensIn != 3100 || s.TokensOut != 610 {
		t.Fatalf("final snapshot: steps=%d in=%d out=%d", s.Steps, s.TokensIn, s.TokensOut)
	}
}
