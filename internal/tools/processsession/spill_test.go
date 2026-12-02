package processsession

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"supercli/internal/system/bgcmd"
	"supercli/internal/system/sysload"
	"supercli/internal/tools/core"
)

// The memory window keeps the newest bytes; with a spill path the full log
// is on disk from the first byte, so early lines are never lost.
func TestSpillBufferKeepsEarlyLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.log")
	b := newSpillBuffer(1024, path)
	_, _ = b.Write([]byte("EARLY\n"))
	if p, _, _ := b.spilled(); p != "" {
		t.Fatal("a buffer that fits in memory spilled to disk")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("quiet output created a log file")
	}
	for i := 0; i < 50; i++ {
		_, _ = b.Write(bytes.Repeat([]byte("y"), 100))
	}
	_, _ = b.Write([]byte("LATE"))
	window, _, omitted := b.readFrom(0, 1<<20)
	if bytes.Contains(window, []byte("EARLY")) || omitted == 0 {
		t.Fatal("setup: the memory window should have dropped the first line")
	}
	full, lost, err := b.fullLog(1 << 20)
	if err != nil || lost != 0 {
		t.Fatalf("fullLog err=%v lost=%d", err, lost)
	}
	want := "EARLY\n" + strings.Repeat("y", 5000) + "LATE"
	if string(full) != want {
		t.Fatalf("full log has %d bytes, want %d (prefix %q)", len(full), len(want), string(full[:min(20, len(full))]))
	}
	b.closeSpill()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("closeSpill left the log file")
	}
}

// A session's output beyond 64 KiB: the result shows the newest output, and
// the complete log (with the first line) is behind the read_output handle.
func TestLongSessionLogReachesReadOutput(t *testing.T) {
	bgcmd.SetOutputDir(t.TempDir())
	tool := New(t.TempDir())
	defer tool.Close()
	start, err := execute(t, tool, map[string]any{"action": "start", "command": helperCommand("flood"), "env": []string{"SUPERCLI_PROCESS_HELPER=1"}, "yield_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"action": "wait", "id": start.ID})
	res, err := tool.Execute(context.Background(), raw)
	if err != nil || res.Err != nil {
		t.Fatalf("wait: %v %v", err, res.Err)
	}
	var snap snapshot
	if err := json.Unmarshal([]byte(res.Text), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.FullLogBytes < 4000*70 || strings.Contains(snap.Stdout, "EARLY_MARKER") || !strings.Contains(snap.Stdout, "LAST_MARKER") {
		t.Fatalf("visible snapshot: full_log_bytes=%d early=%v last=%v", snap.FullLogBytes, strings.Contains(snap.Stdout, "EARLY_MARKER"), strings.Contains(snap.Stdout, "LAST_MARKER"))
	}
	store := core.NewOutputStore()
	content := store.ModelContent("process_session", res)
	i := strings.Index(content, "handle=")
	if i < 0 {
		t.Fatalf("no read_output handle in %q", content[:min(400, len(content))])
	}
	handle := strings.FieldsFunc(content[i+len("handle="):], func(r rune) bool { return r == ';' || r == ']' || r == ' ' || r == '\n' })[0]
	args, _ := json.Marshal(map[string]any{"handle": handle, "query": "EARLY_MARKER"})
	found, _ := store.ReadOutputTool().Fn(context.Background(), args)
	if found.Err != nil || !strings.Contains(found.Text, "EARLY_MARKER first line") {
		t.Fatalf("read_output did not reach the first line: %v %q", found.Err, found.Text)
	}
}

// No fixed cap refuses a start: the fourth and fifth sessions start (the
// old limit was 3), and each start reports the count and the machine load.
func TestStartHasNoFixedSessionCap(t *testing.T) {
	sysload.SetProvider(sysload.Fixed{Cores: 8, CPUPercent: 40, MemUsed: 4 << 30, MemTotal: 16 << 30, DiskBusy: -1})
	defer sysload.SetProvider(nil)
	tool := New(t.TempDir())
	defer tool.Close()
	for i := 1; i <= 5; i++ {
		s, err := execute(t, tool, map[string]any{"action": "start", "command": helperCommand("sleep"), "env": []string{"SUPERCLI_PROCESS_HELPER=1"}, "yield_ms": 0})
		if err != nil {
			t.Fatalf("start %d refused: %v", i, err)
		}
		if s.ActiveSessions != i || !strings.Contains(s.MachineLoad, "CPU 40%") {
			t.Fatalf("start %d facts: active=%d load=%q", i, s.ActiveSessions, s.MachineLoad)
		}
	}
}
