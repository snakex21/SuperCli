package webgui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Visual QA: worker activity showed raw tool names (run_command). Every tool
// any surface registers (the runtime goldens list them) has a label.
func TestEveryRegisteredToolHasALabel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("assets", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join("testdata", "runtime_golden", "*", "*.golden"))
	more, _ := filepath.Glob(filepath.Join("..", "app", "testdata", "runtime_golden", "*", "*.golden"))
	files = append(files, more...)
	if len(files) == 0 {
		t.Fatal("no golden files")
	}
	line := regexp.MustCompile(`(?m)^([a-z_]+) \[`)
	missing := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range line.FindAllSubmatch(b, -1) {
			if name := string(m[1]); en["tool."+name] == "" {
				missing[name] = true
			}
		}
	}
	for name := range missing {
		t.Errorf("tool %q has no tool.%s label", name, name)
	}
}
