package files

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supercli/internal/tools/core"
)

func TestDirSizeRanksFoldersAndFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("zig-out/bin/game.exe", 300_000)
	write("zig-out/lib/a.lib", 100_000)
	write(".zig-cache/o/1/x.o", 50_000)
	write("src/main.zig", 1_000)
	var progress int
	ctx := core.WithToolProgress(context.Background(), func(core.ToolProgress) { progress++ })
	res, err := NewDirSize(root).Execute(ctx, []byte(`{"depth":2,"top":5}`))
	if err != nil {
		t.Fatal(err)
	}
	text := res.Text
	for _, want := range []string{"in 4 files", "zig-out/", "zig-out/bin/", ".zig-cache/", "game.exe", "Biggest folders"} {
		if !strings.Contains(text, want) {
			t.Fatalf("report lacks %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "zig-out/  (") > strings.Index(text, ".zig-cache/  (") {
		t.Fatalf("folders not ranked by size:\n%s", text)
	}
	if strings.Contains(text, "PARTIAL") {
		t.Fatal("complete scan reported partial")
	}
	// depth 1 ranks only the top level.
	res, _ = NewDirSize(root).Execute(context.Background(), []byte(`{"depth":1}`))
	if strings.Contains(res.Text, "zig-out/bin/  (") {
		t.Fatalf("depth 1 listed a second level:\n%s", res.Text)
	}
}

func TestDirSizeCancelledReturnsPartial(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 50; i++ {
		dir := filepath.Join(root, "d", string(rune('a'+i%26)), time.Duration(i).String())
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := NewDirSize(root).Execute(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "PARTIAL: cancelled") {
		t.Fatalf("cancelled scan:\n%s", res.Text)
	}
	if _, err := NewDirSize(root).Execute(context.Background(), []byte(`{"path":"../.."}`)); err == nil {
		t.Fatal("a path outside the sandbox was measured")
	}
}
