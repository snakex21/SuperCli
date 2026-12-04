package webgui

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"supercli/internal/ui/theme"
)

// registeredToolNames lists every tool the model can be given, from the tool
// registry, never from a hand-written list:
//   - the registries every surface (TUI, batch, web, each execution profile)
//     builds at startup, as recorded by the runtime golden tests, which
//     compare them with the live registry;
//   - every tools.Tool a package defines in code, which also finds the tools
//     registered later or only in some setups (command_monitor when a command
//     goes to the background, load_session_image, darwin, mcp_bridge,
//     worker_auto_resume).
func registeredToolNames(t *testing.T) []string {
	t.Helper()
	names := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join("testdata", "runtime_golden", "*", "*.golden"))
	more, _ := filepath.Glob(filepath.Join("..", "app", "testdata", "runtime_golden", "*", "*.golden"))
	files = append(files, more...)
	if len(files) == 0 {
		t.Fatal("no runtime golden files")
	}
	line := regexp.MustCompile(`(?m)^([a-z_0-9]+) \[`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range line.FindAllSubmatch(b, -1) {
			names[string(m[1])] = true
		}
	}
	for _, name := range toolSpecNames(t, "..") {
		names[name] = true
	}
	// The scan must keep finding the tools registered late; if the code
	// moved, fix the scan rather than this list.
	for _, late := range []string{"command_monitor", "load_session_image", "darwin", "worker_auto_resume", "mcp_bridge", "session_recall"} {
		if !names[late] {
			t.Errorf("registry scan lost the late-registered tool %s", late)
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// toolSpecNames returns the Name of every core.Tool composite literal in the
// non-test Go files under root (tools.Tool, core.Tool, or Tool in a package
// that aliases core.Tool), resolving package-level string constants.
func toolSpecNames(t *testing.T, root string) []string {
	t.Helper()
	type pkg struct {
		files  []*ast.File
		consts map[string]string
		alias  bool // "type Tool = core.Tool" or package core itself
	}
	pkgs := map[string]*pkg{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if base := d.Name(); path != root && (base == "testdata" || strings.HasPrefix(base, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		p := pkgs[dir]
		if p == nil {
			p = &pkg{consts: map[string]string{}, alias: file.Name.Name == "core"}
			pkgs[dir] = p
		}
		p.files = append(p.files, file)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					if gen.Tok != token.CONST {
						continue
					}
					for i, name := range s.Names {
						if i < len(s.Values) {
							if lit, ok := s.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								p.consts[name.Name], _ = strconv.Unquote(lit.Value)
							}
						}
					}
				case *ast.TypeSpec:
					if sel, ok := s.Type.(*ast.SelectorExpr); ok && s.Name.Name == "Tool" && s.Assign.IsValid() && sel.Sel.Name == "Tool" {
						if x, ok := sel.X.(*ast.Ident); ok && x.Name == "core" {
							p.alias = true
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range pkgs {
		for _, file := range p.files {
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				switch typ := lit.Type.(type) {
				case *ast.SelectorExpr:
					x, ok := typ.X.(*ast.Ident)
					if !ok || typ.Sel.Name != "Tool" || (x.Name != "tools" && x.Name != "core") {
						return true
					}
				case *ast.Ident:
					if typ.Name != "Tool" || !p.alias {
						return true
					}
				default:
					return true
				}
				for _, elt := range lit.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if key, isIdent := kv.Key.(*ast.Ident); !ok || !isIdent || key.Name != "Name" {
						continue
					}
					switch v := kv.Value.(type) {
					case *ast.BasicLit:
						if name, err := strconv.Unquote(v.Value); err == nil && name != "" {
							out = append(out, name)
						}
					case *ast.Ident:
						if name := p.consts[v.Name]; name != "" {
							out = append(out, name)
						}
					}
				}
				return true
			})
		}
	}
	return out
}

func readLocaleDir(t *testing.T, dir string) map[string]map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no locales in %s: %v", dir, err)
	}
	out := map[string]map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var messages map[string]string
		if err := json.Unmarshal(raw, &messages); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out[strings.TrimSuffix(filepath.Base(f), ".json")] = messages
	}
	return out
}

// Labels that are the same word in English and this language.
var sameAsEnglishLabel = map[string]bool{
	"da/browser": true, "de/browser": true, "it/browser": true, "nl/browser": true, "ro/browser": true,
	"fr/consult": true, "fr/scratchpad": true, "lv/process_session": true, "sv/process_session": true,
	"it/send_screenshot": true, "de/task": true,
}

// Visual QA: worker activity showed raw tool names (run_command, then
// command_monitor without a glyph or colour, and "Notatki robocze" without a
// glyph). Every registered tool has, in the GUI and the TUI, a translated
// label in every UI language, a kind (glyph and colour) and the same kind in
// both front ends.
func TestEveryRegisteredToolHasLabelKindAndTranslations(t *testing.T) {
	tools := registeredToolNames(t)
	gui := readLocaleDir(t, filepath.Join("assets", "locales"))
	tui := readLocaleDir(t, filepath.Join("..", "system", "uilang", "catalogs"))
	if len(gui) != 27 || len(tui) != 27 {
		t.Fatalf("expected 27 UI languages, GUI %d, TUI %d", len(gui), len(tui))
	}
	js, err := os.ReadFile(filepath.Join("assets", "js", "04-transcript.js"))
	if err != nil {
		t.Fatal(err)
	}
	table := regexp.MustCompile(`(?s)var TOOL_KINDS = (\{.*?\});`).FindSubmatch(js)
	if table == nil {
		t.Fatal("04-transcript.js has no TOOL_KINDS table")
	}
	var guiKinds map[string]string
	if err := json.Unmarshal(table[1], &guiKinds); err != nil {
		t.Fatalf("TOOL_KINDS is not a plain table: %v", err)
	}
	tuiKinds := theme.ToolKindNames()
	for name, kind := range guiKinds {
		if tuiKinds[name] != kind {
			t.Errorf("tool %s: GUI kind %q, TUI kind %q", name, kind, tuiKinds[name])
		}
	}
	for name := range tuiKinds {
		if _, ok := guiKinds[name]; !ok {
			t.Errorf("tool %s has a TUI kind but no GUI kind", name)
		}
	}
	css, err := os.ReadFile(filepath.Join("assets", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range theme.ToolKinds {
		glyph := `\` + strings.ToUpper(strconv.FormatInt(int64([]rune(kind.Glyph)[0]), 16))
		if kind.Glyph == "$" {
			glyph = "$"
		}
		for _, sel := range []string{".tool-row.tk-" + kind.Name + " .tname", ".task-activity-item.tk-" + kind.Name + " .activity-name"} {
			if !strings.Contains(string(css), sel+`::before { content: "`+glyph+`\00a0"; }`) {
				t.Errorf("app.css: %s has no %s glyph", sel, kind.Glyph)
			}
			if !strings.Contains(string(css), sel+", "+sel+"::before { color: var("+kind.CSSVar+"); }") {
				t.Errorf("app.css: %s is not coloured with %s", sel, kind.CSSVar)
			}
		}
	}
	aliases := map[string]string{"load_session_image": "read_image", "run_command": "ctx_execute"}
	for _, name := range tools {
		if _, ok := guiKinds[name]; !ok {
			t.Errorf("tool %s: no kind in TOOL_KINDS (04-transcript.js)", name)
		}
		if _, ok := theme.ToolKindOf(name); !ok {
			t.Errorf("tool %s: no kind in theme.ToolKinds (TUI)", name)
		}
		key := "tool." + name
		if alias := aliases[name]; alias != "" {
			key = "tool." + alias
		}
		english := gui["en"][key]
		for lang, messages := range gui {
			label := messages[key]
			switch {
			case label == "":
				t.Errorf("GUI %s: tool %s has no %s label", lang, name, key)
			case lang != "en" && label == english && !sameAsEnglishLabel[lang+"/"+strings.TrimPrefix(key, "tool.")]:
				t.Errorf("GUI %s: %s is the English text %q", lang, key, label)
			}
			if got := tui[lang]["tui.tool."+name]; got != label {
				t.Errorf("TUI %s: tui.tool.%s = %q, GUI label %q", lang, name, got, label)
			}
		}
	}
	for _, key := range []string{"toolHint.enableOn", "toolHint.enableOff", "toolHint.monitorList", "toolHint.monitorLoad",
		"toolHint.monitorStatus", "toolHint.monitorOutput", "toolHint.monitorWatch", "toolHint.monitorKill",
		"toolHint.monitorAfter", "toolHint.monitorMatch", "toolHint.or"} {
		for lang, messages := range gui {
			if messages[key] == "" || (lang != "en" && messages[key] == gui["en"][key]) {
				t.Errorf("GUI %s: %s missing or English", lang, key)
			}
			if tui[lang]["tui."+key] != messages[key] {
				t.Errorf("TUI %s: tui.%s differs from the GUI", lang, key)
			}
		}
	}
	t.Logf("%d registered tools: %s", len(tools), strings.Join(tools, " "))
}
