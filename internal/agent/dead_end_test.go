package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"supercli/internal/checkpoint"
	"supercli/internal/llm"
	"supercli/internal/tools"
	"supercli/internal/tools/sandbox"
)

func TestDeadEndClassIgnoresNamesPathsAndNumbers(t *testing.T) {
	a := deadEndClass(`checkpoint before create_file (tool did not run): checkpoint turn no longer accepts mutations`)
	b := deadEndClass(`checkpoint before create_file (tool did not run): checkpoint turn no longer accepts mutations`)
	c := deadEndClass(`write C:\work\a\native_bed_tiles.zig: access denied (code 5)`)
	d := deadEndClass(`write C:\work\b\native_bed_color.zig: access denied (code 5)`)
	if a != b || c != d || a == c {
		t.Fatalf("classes: %q %q %q %q", a, b, c, d)
	}
}

// Worker 312: file changes refused with the same error, each time with other
// arguments, between successful reads, until the 300-step safety net. The
// dead-end stop ends such a worker after deadEndLimit failures with one
// report; the reads in between do not reset the count.
func TestWorkerStopsAtFileChangeDeadEnd(t *testing.T) {
	var scripts [][]llm.Delta
	call := func(id, name string, args map[string]any) []llm.Delta {
		raw, _ := json.Marshal(args)
		return []llm.Delta{{ToolCall: &llm.ToolCall{ID: id, Name: name, Arguments: string(raw)}}, {FinishReason: "tool_calls"}}
	}
	for i := 0; i < 12; i++ {
		scripts = append(scripts, call(fmt.Sprintf("w%d", i), "create_file", map[string]any{"path": fmt.Sprintf("stage/native_bed_%d.zig", i), "content": fmt.Sprintf("const v = %d;\n", i)}))
		scripts = append(scripts, call(fmt.Sprintf("r%d", i), "read_lines", map[string]any{"path": "native_bed.zig"}))
	}
	scripts = append(scripts, []llm.Delta{{Content: "Raport: zapisy plików są odrzucane."}, {FinishReason: "stop"}})
	provider := &stubProvider{name: "dead-end", scripts: scripts}
	writes, reads := 0, 0
	reg := tools.NewRegistry()
	reg.MustRegister(tools.Tool{Name: "create_file", Description: "create", Schema: `{"type":"object"}`, Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
		writes++
		return tools.Result{Err: fmt.Errorf("checkpoint before create_file (tool did not run): %w", checkpoint.ErrTurnSealed)}, nil
	}})
	reg.MustRegister(tools.Tool{Name: "read_lines", Description: "read", Schema: `{"type":"object"}`, ReadOnly: true, Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
		reads++
		return tools.Result{Text: fmt.Sprintf("1 | const color = %d;", reads)}, nil
	}})
	l, err := NewLoop(LoopConfig{Provider: provider, Registry: reg, BaseDir: t.TempDir(), MaxSteps: 300})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), workerRunKey{}, true)
	ch, err := l.Run(ctx, "Dokończ łóżko")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	for ev := range ch {
		if n, ok := ev.(NoticeEvent); ok && strings.Contains(n.Text, "stopped this worker") {
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("no dead-end stop after %d refused writes and %d reads", writes, reads)
	}
	if writes != deadEndLimit {
		t.Fatalf("worker kept writing after the dead end: %d refused writes (limit %d), %d reads", writes, deadEndLimit, reads)
	}
	if reads < deadEndLimit-1 {
		t.Fatalf("the reads in between were not interleaved: %d", reads)
	}
	last := l.Messages[len(l.Messages)-1]
	if last.Role != llm.RoleAssistant {
		t.Fatalf("no final report after the stop: %+v", last)
	}
	// A successful file change resets the count.
	var d deadEndTracker
	for i := 0; i < deadEndLimit-1; i++ {
		d.failure("create_file", fs.ErrPermission)
	}
	d.success()
	d.failure("create_file", fs.ErrPermission)
	if _, _, _, _, due := d.due(); due {
		t.Fatal("a successful change did not reset the count")
	}
}

// Only typed refusals by the environment are a dead end; the same
// ordinary failure five times (a patch that does not apply) is reported as
// not refused, whatever its words ("access denied" in a message is text,
// not a refusal).
func TestDeadEndCountsOnlyTypedRefusals(t *testing.T) {
	var d deadEndTracker
	for i := 0; i < deadEndLimit; i++ {
		d.failure("edit_file", fmt.Errorf("write a%d.go: %w", i, sandbox.ErrDenied))
	}
	if _, _, _, refused, due := d.due(); !due || !refused {
		t.Fatalf("sandbox refusals: due=%v refused=%v", due, refused)
	}
	for i := 0; i < deadEndLimit; i++ {
		d.failure("edit_file", errors.New("old_string not found: access denied by the patch rules"))
	}
	if _, _, _, refused, due := d.due(); !due || refused {
		t.Fatalf("ordinary failures: due=%v refused=%v", due, refused)
	}
}

// An ordinary repeated failure no longer takes the worker's tools away with a
// forced final reply: the worker is paused for the coordinator with the
// evidence (a loop pause), its context kept.
func TestWorkerOrdinaryFailuresEscalateInsteadOfStopping(t *testing.T) {
	var scripts [][]llm.Delta
	for i := 0; i < 8; i++ {
		raw, _ := json.Marshal(map[string]any{"path": fmt.Sprintf("f%d.go", i), "content": fmt.Sprintf("v%d", i)})
		scripts = append(scripts, []llm.Delta{{ToolCall: &llm.ToolCall{ID: fmt.Sprintf("e%d", i), Name: "create_file", Arguments: string(raw)}}, {FinishReason: "tool_calls"}})
	}
	provider := &stubProvider{name: "flaky-edits", scripts: scripts}
	reg := tools.NewRegistry()
	edits := 0
	reg.MustRegister(tools.Tool{Name: "create_file", Description: "edit", Schema: `{"type":"object"}`, Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
		edits++
		return tools.Result{Err: errors.New("parent folder is being renamed, try again")}, nil
	}})
	l, err := NewLoop(LoopConfig{Provider: provider, Registry: reg, BaseDir: t.TempDir(), MaxSteps: 300})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), workerRunKey{}, true)
	ch, err := l.Run(ctx, "Popraw pliki")
	if err != nil {
		t.Fatal(err)
	}
	var loopErr *LoopError
	for ev := range ch {
		if n, ok := ev.(NoticeEvent); ok && strings.Contains(n.Text, "stopped this worker") {
			t.Fatalf("ordinary failures stopped the worker: %q", n.Text)
		}
		if e, ok := ev.(ErrorEvent); ok {
			loopErr, _ = AsLoop(e.Err)
		}
	}
	if loopErr == nil || !strings.Contains(loopErr.Error(), "file changes in a row failed with the same kind of error") {
		t.Fatalf("no escalation after %d failed edits: %v", edits, loopErr)
	}
	if l.finalReplyOnly {
		t.Fatal("the worker's tools were taken away")
	}
}
