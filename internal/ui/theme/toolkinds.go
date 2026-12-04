package theme

// ToolKind is what a tool does, shown the same way in both front ends: a
// glyph before the tool's label and a colour on both. The GUI declares the
// same table (TOOL_KINDS in webgui/assets/js/04-transcript.js, .tk-<name>
// rules in app.css); webgui's tool label test keeps the two in step and
// requires a kind for every tool the registry can hold.
type ToolKind struct {
	Name   string // CSS class suffix: tk-<Name>
	Glyph  string
	CSSVar string // app.css custom property of the colour
	Color  Pair
}

// ToolKinds lists every kind. Status colours stay separate: a failed or
// denied call takes the status colour whatever its kind.
var ToolKinds = []ToolKind{
	{Name: "read", Glyph: "◇", CSSVar: "--hl-fn", Color: Pair{Light: "#1e66f5", Dark: "#82aaff"}},
	{Name: "write", Glyph: "◆", CSSVar: "--hl-add", Color: Pair{Light: "#1f7a35", Dark: "#7fd18b"}},
	{Name: "run", Glyph: "$", CSSVar: "--hl-type", Color: Pair{Light: "#9a6700", Dark: "#e5c07b"}},
	{Name: "web", Glyph: "◎", CSSVar: "--hl-kw", Color: Pair{Light: "#8839ef", Dark: "#c792ea"}},
	// Workers, delegation and other models.
	{Name: "agent", Glyph: "◈", CSSVar: "--hl-attr", Color: Pair{Light: "#0b7285", Dark: "#89ddff"}},
	// The model's own bookkeeping: goal, notes, questions, tool discovery.
	{Name: "plan", Glyph: "▤", CSSVar: "--hl-meta", Color: Pair{Light: "#6b6b78", Dark: "#8f9bb3"}},
	// Pictures and videos made, captured or shown.
	{Name: "media", Glyph: "▣", CSSVar: "--hl-lit", Color: Pair{Light: "#c2410c", Dark: "#f78c6c"}},
}

// toolKinds maps each tool name to its kind. Names models use for our tools
// (load_session_image, run_command) and older line-edit tools are included.
var toolKinds = map[string]string{
	"read_lines": "read", "read_many": "read", "read_context": "read", "read_output": "read",
	"read_image": "read", "load_session_image": "read", "read_docx": "read", "read_xlsx": "read",
	"read_pdf": "read", "read_zip": "read", "list_dir": "read", "dir_size": "read",
	"search_code": "read", "search_history": "read", "session_recall": "read", "recall": "read",
	"code_intel": "read",

	"write_file": "write", "create_file": "write", "patch_file": "write", "edit_files": "write",
	"edit_docx": "write", "edit_xlsx": "write", "make_dir": "write", "move": "write", "copy": "write",
	"trash": "write", "remember": "write", "edit_line": "write", "edit_lines": "write",
	"insert_after": "write", "delete_lines": "write",

	"ctx_execute": "run", "run_command": "run", "process_session": "run", "command_monitor": "run",
	"bench_slot": "run", "host_power": "run", "headless_control": "run",

	"web_fetch": "web", "web_search": "web", "web_lookup": "web", "web_download": "web",
	"browser": "web", "mcp_bridge": "web", "check_library_alternatives": "web",
	"outlook_mail": "web", "thunderbird_mail": "web",

	"task": "agent", "send_message": "agent", "task_stop": "agent", "worker_auto_resume": "agent",
	"darwin": "agent", "consult": "agent",

	"goal": "plan", "scratchpad": "plan", "ask_user": "plan", "hide_messages": "plan",
	"tool_search": "plan", "apply_skill": "plan", "invoke_tool": "plan",

	"generate_image": "media", "generate_video": "media", "show_media": "media", "send_screenshot": "media",
}

// ToolKindOf returns the kind of a tool; ok is false for a tool without one
// (an MCP server's own tool, a name a model made up).
func ToolKindOf(tool string) (ToolKind, bool) {
	name, ok := toolKinds[tool]
	if !ok {
		return ToolKind{}, false
	}
	for _, kind := range ToolKinds {
		if kind.Name == name {
			return kind, true
		}
	}
	return ToolKind{}, false
}

// ToolKindNames returns tool name -> kind name, for the GUI drift test.
func ToolKindNames() map[string]string {
	out := make(map[string]string, len(toolKinds))
	for tool, kind := range toolKinds {
		out[tool] = kind
	}
	return out
}
