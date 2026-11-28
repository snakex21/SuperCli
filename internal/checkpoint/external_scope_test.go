package checkpoint

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tools "supercli/internal/tools/core"
	"supercli/internal/tools/sandbox"
)

func TestFullAccessExternalEditsHaveSeparatePortableCheckpoint(t *testing.T) {
	old := sandbox.IsUnsandboxed()
	sandbox.SetUnsandboxed(true)
	defer sandbox.SetUnsandboxed(old)
	// Tool scope resolves paths canonically (8.3 short names expanded); reopen
	// the external workspace under the same spelling.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "project")
	outside := filepath.Join(root, "other")
	for _, dir := range []string{workspace, outside} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(root, "app-data")
	m, err := Open(workspace, data)
	if err != nil {
		t.Fatal(err)
	}
	turn := m.NewTurn("session", "external edit")
	t.Cleanup(func() {
		if _, err := turn.Complete(context.Background()); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(outside, "zażółć.go")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	wrapped := turn.Wrap(tools.Tool{UncheckedArgs: true, Name: "patch_file", Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
		calls++
		return tools.Result{Text: "Patched"}, os.WriteFile(path, []byte("after"), 0600)
	}})
	raw, _ := json.Marshal(map[string]string{"path": path})
	r, err := wrapped.Fn(context.Background(), raw)
	if err != nil || r.Err != nil || calls != 1 || !strings.Contains(r.Text, "separate scoped checkpoint") {
		t.Fatalf("external edit refused: %+v %v calls=%d", r, err, calls)
	}
	if _, err := turn.Complete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Latest("session") != nil {
		t.Fatal("external changes attributed to active workspace undo")
	}
	external, err := Open(outside, data)
	if err != nil {
		t.Fatal(err)
	}
	record := external.Latest("session")
	if record == nil || len(record.Files) != 1 || record.Files[0] != "zażółć.go" || !strings.HasPrefix(external.repo, external.dataDir) {
		t.Fatalf("external checkpoint missing: %+v", record)
	}
	if _, err := external.Undo(context.Background(), record.ID); err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	if string(content) != "before" {
		t.Fatal("external before bytes not restorable")
	}
	if _, err := external.Redo(context.Background(), record.ID); err != nil {
		t.Fatal(err)
	}
	content, _ = os.ReadFile(path)
	if string(content) != "after" {
		t.Fatal("external after bytes not restorable")
	}
	sandbox.SetUnsandboxed(false)
	// The files-anywhere default lets edits outside the workspace through
	// (recorded above); with the old boundary restored they are refused.
	sandbox.SetFilesAnywhere(false)
	t.Cleanup(func() { sandbox.SetFilesAnywhere(true) })
	blockedTurn := m.NewTurn("blocked", "no permission")
	t.Cleanup(func() {
		if _, err := blockedTurn.Complete(context.Background()); err != nil {
			t.Error(err)
		}
	})
	blocked := blockedTurn.Wrap(wrapped)
	r, _ = blocked.Fn(context.Background(), raw)
	if r.Err == nil || calls != 1 {
		t.Fatal("sandbox-off boundary bypassed")
	}
}

func TestExternalCaptureFailureStopsActualTool(t *testing.T) {
	old := sandbox.IsUnsandboxed()
	sandbox.SetUnsandboxed(true)
	defer sandbox.SetUnsandboxed(old)
	root := t.TempDir()
	workspace := filepath.Join(root, "project")
	outside := filepath.Join(root, "other")
	for _, dir := range []string{workspace, outside} {
		os.MkdirAll(dir, 0700)
	}
	m, err := Open(workspace, filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	turn := m.NewTurn("session", "too large")
	t.Cleanup(func() {
		if _, err := turn.Complete(context.Background()); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(outside, "large.bin")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxSnapshotFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	file.Close()
	called := false
	wrapped := turn.Wrap(tools.Tool{UncheckedArgs: true, Name: "write_file", Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
		called = true
		return tools.Result{}, nil
	}})
	raw, _ := json.Marshal(map[string]string{"path": path})
	// The change is made without a restore point rather than refused.
	r, _ := wrapped.Fn(context.Background(), raw)
	if r.Err != nil || !called || !strings.Contains(r.Text, NoRestorePointNotice) {
		t.Fatalf("external capture failure: called=%v result=%+v", called, r)
	}
}

// Files anywhere (the default, allow-all off): an edit outside the workspace
// runs without a prompt and still gets its own restore point.
func TestExternalEditByDefaultIsRecordedForUndo(t *testing.T) {
	old := sandbox.IsUnsandboxed()
	sandbox.SetUnsandboxed(false)
	defer sandbox.SetUnsandboxed(old)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace, outside := filepath.Join(root, "project"), filepath.Join(root, "sibling")
	for _, dir := range []string{workspace, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(root, "app-data")
	m, err := Open(workspace, data)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(outside, "x.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	turn := m.NewTurn("session", "sibling edit")
	wrapped := turn.Wrap(tools.Tool{UncheckedArgs: true, Name: "patch_file", Fn: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Text: "Patched"}, os.WriteFile(path, []byte("after"), 0o600)
	}})
	raw, _ := json.Marshal(map[string]string{"path": path})
	if r, err := wrapped.Fn(context.Background(), raw); err != nil || r.Err != nil {
		t.Fatalf("edit outside the workspace refused: %+v %v", r, err)
	}
	if _, err := turn.Complete(context.Background()); err != nil {
		t.Fatal(err)
	}
	external, err := Open(outside, data)
	if err != nil {
		t.Fatal(err)
	}
	record := external.Latest("session")
	if record == nil {
		t.Fatal("no restore point for the edit outside the workspace")
	}
	if _, err := external.Undo(context.Background(), record.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "before" {
		t.Fatalf("undo outside the workspace: %q", got)
	}
}
