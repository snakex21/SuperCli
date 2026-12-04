package theme

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Each tool kind's TUI colour is the GUI's colour for the same kind.
func TestToolKindColoursMatchGUI(t *testing.T) {
	data, err := os.ReadFile("../../webgui/assets/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(data), "")
	dark := cssBlock(t, css, ":root")
	light := cssBlock(t, css, `:root[data-theme="light"]`)
	seen := map[string]bool{}
	for _, kind := range ToolKinds {
		if seen[kind.Name] || kind.Glyph == "" {
			t.Errorf("kind %q: duplicate or without a glyph", kind.Name)
		}
		seen[kind.Name] = true
		if got := dark[kind.CSSVar]; got != strings.ToLower(kind.Color.Dark) {
			t.Errorf("kind %s: dark %s = %q, TUI %q", kind.Name, kind.CSSVar, got, kind.Color.Dark)
		}
		if got := light[kind.CSSVar]; got != strings.ToLower(kind.Color.Light) {
			t.Errorf("kind %s: light %s = %q, TUI %q", kind.Name, kind.CSSVar, got, kind.Color.Light)
		}
	}
	for tool, kind := range ToolKindNames() {
		if !seen[kind] {
			t.Errorf("tool %s has unknown kind %q", tool, kind)
		}
	}
}
