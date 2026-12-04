package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"

	"supercli/internal/ui/theme"
)

// toolLabel is the translated label of a tool ("Odczyt pliku"), the same
// words as the GUI's tool.<name>; a tool without one (an MCP server's own
// tool, a made-up name) keeps its name.
func toolLabel(language, name string) string {
	key := "tui.tool." + name
	if label := textFor(language, key); label != key && label != "" {
		return label
	}
	return name
}

// toolStyle colours a tool by its kind (theme.ToolKinds, the GUI's tk-*
// colours); a tool without a kind keeps the plain tool-name style.
func (m Marker) toolStyle(name string) lipgloss.Style {
	kind, ok := theme.ToolKindOf(name)
	if !ok || m.p.renderer == nil {
		return m.p.ToolName
	}
	return m.p.renderer.NewStyle().Foreground(adaptive(kind.Color)).Bold(true)
}

// toolTitle is the kind glyph and the label, "◇ Odczyt pliku".
func (m Marker) toolTitle(name string) string {
	if kind, ok := theme.ToolKindOf(name); ok {
		return m.toolStyle(name).Render(kind.Glyph + " " + toolLabel(m.language, name))
	}
	return m.p.ToolName.Render("> " + toolLabel(m.language, name))
}

// Background commands by id, from the note a command leaves when it moves to
// the background (agent/background_command.go) and from a worker's command
// list, so a command_monitor call names the command, not its id.
var backgroundCommands = struct {
	sync.Mutex
	names map[string]string
}{names: map[string]string{}}

var backgroundCommandNote = regexp.MustCompile(`(?s)<id>(bgcmd-[^<\s]+)</id>.*?<command>(.*?)</command>`)

func noteBackgroundCommands(text string) {
	if !strings.Contains(text, "<background-command") {
		return
	}
	backgroundCommands.Lock()
	defer backgroundCommands.Unlock()
	for _, part := range strings.Split(text, "</background-command") {
		if m := backgroundCommandNote.FindStringSubmatch(part); m != nil {
			backgroundCommands.names[m[1]] = strings.TrimSpace(m[2])
		}
	}
}

func noteBackgroundCommand(id, command string) {
	if id == "" || command == "" {
		return
	}
	backgroundCommands.Lock()
	backgroundCommands.names[id] = command
	backgroundCommands.Unlock()
}

func backgroundCommandName(id string) string {
	backgroundCommands.Lock()
	defer backgroundCommands.Unlock()
	return backgroundCommands.names[id]
}

// summarizeToolCall is the one-line summary of a call: the tool's own
// summary where the generic one would lose the point, else summarizeToolArgs.
func summarizeToolCall(name, args, language string) string {
	tr := func(key string) string { return textFor(language, key) }
	var a map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(args)), &a) != nil {
		return summarizeToolArgs(args, language)
	}
	str := func(key string) string {
		s, _ := a[key].(string)
		return strings.TrimSpace(s)
	}
	switch name {
	case "command_monitor":
		action := str("action")
		parts := []string{action}
		if key, ok := map[string]string{"list": "monitorList", "load": "monitorLoad", "status": "monitorStatus",
			"output": "monitorOutput", "watch": "monitorWatch", "kill": "monitorKill"}[action]; ok {
			parts[0] = tr("tui.toolHint." + key)
		}
		if id := str("id"); id != "" {
			if command := backgroundCommandName(id); command != "" {
				parts = append(parts, "$ "+command)
			} else {
				parts = append(parts, id)
			}
		}
		if action == "watch" {
			var when []string
			if minutes, ok := a["after_minutes"].(float64); ok && minutes > 0 {
				when = append(when, strings.ReplaceAll(tr("tui.toolHint.monitorAfter"), "{min}", strconv.FormatFloat(minutes, 'f', -1, 64)))
			}
			if pattern := str("pattern"); pattern != "" {
				when = append(when, strings.ReplaceAll(tr("tui.toolHint.monitorMatch"), "{pattern}", "/"+pattern+"/"))
			}
			if len(when) > 0 {
				parts = append(parts, strings.Join(when, " "+tr("tui.toolHint.or")+" "))
			}
		}
		return truncateToolText(strings.Join(nonEmpty(parts), " · "), 88)
	case "worker_auto_resume":
		if enable, ok := a["enable"].(bool); ok {
			if enable {
				return tr("tui.toolHint.enableOn")
			}
			return tr("tui.toolHint.enableOff")
		}
	case "send_message":
		if to, message := str("to"), str("message"); to != "" || message != "" {
			return truncateToolText(strings.Join(nonEmpty([]string{to, oneLine(message)}), " · "), 88)
		}
	case "invoke_tool":
		if tool := str("tool"); tool != "" {
			inner, _ := json.Marshal(a["args"])
			summary := summarizeToolCall(tool, string(inner), language)
			if summary == tr("tui.view_markers.34e0293ce7") {
				summary = ""
			}
			return truncateToolText(strings.Join(nonEmpty([]string{toolLabel(language, tool), summary}), " · "), 88)
		}
	case "hide_messages":
		from, okFrom := jsonNumber(a["from"])
		to, okTo := jsonNumber(a["to"])
		if okFrom || okTo {
			return fmt.Sprintf("%d–%d", from, to)
		}
	}
	summary := summarizeToolArgs(args, language)
	// "click · #submit", "definition · main.go · 12": what the call does
	// first (action, or op for the mail tools), then its subject.
	verb := str("action")
	if verb == "" {
		verb = str("op")
	}
	if verb != "" && summary != tr("tui.view_markers.34e0293ce7") && !strings.HasPrefix(summary, verb) {
		return truncateToolText(verb+" · "+summary, 88)
	}
	if verb != "" && summary == tr("tui.view_markers.34e0293ce7") {
		return verb
	}
	return summary
}

func nonEmpty(parts []string) []string {
	out := parts[:0]
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			out = append(out, part)
		}
	}
	return out
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }
