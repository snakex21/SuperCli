package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Visual QA: command_monitor showed its raw name and the "pattern" value
// alone. A call reads as its label, its action and, for a check-in, the
// command and when the check-in comes.
func TestToolCallShowsLabelGlyphAndMonitorSummary(t *testing.T) {
	noteBackgroundCommands("<background-command>\n<id>bgcmd-7-ab12</id>\n<status>running</status>\n<command>go test ./...</command>\n</background-command>")
	for _, tc := range []struct {
		lang, name, args string
		want             []string
	}{
		{"en", "command_monitor", `{"action":"list"}`, []string{"$ Background commands", "running commands"}},
		{"pl", "command_monitor", `{"action":"list"}`, []string{"$ Polecenia w tle", "uruchomione polecenia"}},
		{"en", "command_monitor", `{"action":"watch","id":"bgcmd-7-ab12","after_minutes":5,"pattern":"FAIL"}`,
			[]string{"check-in", "$ go test ./...", "in 5 min or when output matches /FAIL/"}},
		{"en", "command_monitor", `{"action":"status","id":"bgcmd-9-unknown"}`, []string{"status", "bgcmd-9-unknown"}},
		{"pl", "scratchpad", `{"action":"write","name":"plan","text":"krok 1"}`, []string{"▤ Notatki robocze", "write · plan"}},
		{"pl", "worker_auto_resume", `{"enable":true}`, []string{"◈ Automatyczne wznawianie", "włączenie"}},
		{"en", "send_message", `{"to":"worker-2","message":"also check\nthe docs"}`, []string{"◈ ", "worker-2 · also check the docs"}},
		{"en", "invoke_tool", `{"tool":"read_lines","args":{"file":"a.go"}}`, []string{"▤ ", "Read file · a.go"}},
		{"en", "browser", `{"action":"open","url":"https://example.test"}`, []string{"◎ Browser", "open · https://example.test"}},
		{"en", "generate_image", `{"prompt":"a red fox"}`, []string{"▣ ", "a red fox"}},
	} {
		got := ansi.Strip(NewMarker(NoColorPalette(), tc.lang).ToolCall(tc.name, tc.args))
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s %s %s: %q lacks %q", tc.lang, tc.name, tc.args, got, want)
			}
		}
		if strings.Contains(got, tc.name) && tc.name != "browser" {
			t.Errorf("%s: raw tool name shown: %q", tc.name, got)
		}
	}
}
