// Package cmdhistory records how long tool calls take and answers "how long
// does this kind of command usually run". It is pure bookkeeping: nothing
// here refuses, delays or stops work. Background-command monitoring
// (internal/agent/bgcmd) reads the history to tell a model whether a running
// command is unusually slow.
package cmdhistory

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// maxPatternTokens bounds a pattern: the first words name the command; long
// tails (file lists, test names) only split the history into single runs.
const maxPatternTokens = 6

// interpreters run a script named by their first non-flag argument; the
// script, not the interpreter, names the command ("check.py gui-build").
var interpreters = map[string]bool{
	"python": true, "python3": true, "py": true, "node": true, "deno": true, "bun": true,
	"ruby": true, "perl": true, "php": true, "bash": true, "sh": true, "zsh": true,
	"pwsh": true, "powershell": true,
}

// shells take a script text after /c or -c / -Command; it is split into
// words and normalized like argv.
var shellScriptFlags = map[string]bool{"/c": true, "/k": true, "-c": true, "-command": true}

var (
	numberRE   = regexp.MustCompile(`^[0-9][0-9._:]*$`)
	hexRE      = regexp.MustCompile(`^[0-9a-f]{7,}$`)
	identRE    = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,24}$`)
	fileExtRE  = regexp.MustCompile(`\.[A-Za-z0-9]{1,5}$`)
	spaceSplit = regexp.MustCompile(`\s+`)
)

// CommandPattern turns an argv into a stable grouping key: the executable or
// script base name, subcommands and flag names, with paths, numbers, hashes
// and long free text replaced. "python C:\x\check.py gui-build --jobs 8" and
// "py check.py gui-build --jobs 16" both become "check.py gui-build --jobs <n>".
func CommandPattern(argv []string) string {
	argv = expandShell(argv)
	if len(argv) == 0 {
		return ""
	}
	exe := baseName(argv[0])
	rest := argv[1:]
	if interpreters[exe] {
		for i, a := range rest {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if fileExtRE.MatchString(a) || strings.ContainsAny(a, `/\`) {
				exe, rest = strings.ToLower(filepath.Base(strings.ReplaceAll(a, `\`, "/"))), rest[i+1:]
			}
			break
		}
	}
	out := []string{exe}
	for _, a := range rest {
		if len(out) >= maxPatternTokens {
			break
		}
		if t := normalizeArg(a); t != "" && (len(out) == 0 || out[len(out)-1] != t || t[0] != '<') {
			out = append(out, t)
		}
	}
	return strings.Join(out, " ")
}

// expandShell replaces "cmd /c <script>" or "powershell -Command <script>"
// with the script's words, so the shell wrapper does not hide the command.
func expandShell(argv []string) []string {
	if len(argv) < 2 {
		return argv
	}
	exe := baseName(argv[0])
	if exe != "cmd" && exe != "powershell" && exe != "pwsh" && exe != "bash" && exe != "sh" {
		return argv
	}
	for i := 1; i < len(argv); i++ {
		if shellScriptFlags[strings.ToLower(argv[i])] && i+1 < len(argv) {
			script := strings.Join(argv[i+1:], " ")
			// The first command of a chain names it ("cd x && zig build").
			for _, sep := range []string{"&&", "||", ";", "|"} {
				parts := strings.Split(script, sep)
				if len(parts) > 1 {
					best := parts[0]
					for _, p := range parts {
						if !isTrivialShellStep(p) {
							best = p
							break
						}
					}
					script = best
				}
			}
			words := spaceSplit.Split(strings.TrimSpace(strings.Trim(script, `"'`)), -1)
			var out []string
			for _, w := range words {
				if w = strings.Trim(w, `"'&`); w != "" {
					out = append(out, w)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return argv
}

func isTrivialShellStep(s string) bool {
	f := strings.Fields(strings.TrimSpace(s))
	if len(f) == 0 {
		return true
	}
	switch strings.ToLower(f[0]) {
	case "cd", "set", "pushd", "popd", "echo", "set-location", "$env:", "export", "chcp":
		return true
	}
	return strings.HasPrefix(f[0], "$env:")
}

func baseName(exe string) string {
	exe = strings.Trim(exe, `"'`)
	exe = filepath.Base(strings.ReplaceAll(exe, `\`, "/"))
	exe = strings.ToLower(exe)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		exe = strings.TrimSuffix(exe, ext)
	}
	return exe
}

// normalizeArg keeps words that select what runs (subcommands, flag names,
// short option values such as -Doptimize=ReleaseFast) and replaces what
// varies between otherwise equal runs.
func normalizeArg(a string) string {
	a = strings.Trim(a, `"'`)
	if a == "" {
		return ""
	}
	if strings.HasPrefix(a, "-") {
		name, value, hasValue := strings.Cut(a, "=")
		if !hasValue {
			return a
		}
		if identRE.MatchString(value) && !numberRE.MatchString(value) && !strings.ContainsAny(value, `/\`) {
			return name + "=" + value
		}
		return name + "=" + placeholder(value)
	}
	return placeholder(a)
}

func placeholder(a string) string {
	switch {
	case numberRE.MatchString(a):
		return "<n>"
	case hexRE.MatchString(strings.ToLower(a)):
		return "<hash>"
	case strings.ContainsAny(a, `/\`):
		// A path: its last element still says what it is (a test file).
		base := filepath.Base(strings.ReplaceAll(a, `\`, "/"))
		if fileExtRE.MatchString(base) && len(base) <= 40 {
			return base
		}
		return "<path>"
	case strings.IndexFunc(a, unicode.IsSpace) >= 0 || len(a) > 40:
		return "<text>"
	}
	return a
}

// ToolPattern is the grouping key of one tool call: commands by their
// normalized argv, process sessions by their start command, every other tool
// by its name alone (their durations still matter, but not per argument).
func ToolPattern(tool string, args json.RawMessage) string {
	switch tool {
	case "ctx_execute", "bash", "shell", "run_command":
		var a struct {
			Command json.RawMessage `json:"command"`
		}
		if json.Unmarshal(args, &a) != nil {
			return ""
		}
		var argv []string
		if json.Unmarshal(a.Command, &argv) != nil {
			var text string
			if json.Unmarshal(a.Command, &text) != nil {
				return ""
			}
			argv = []string{"sh", "-c", text}
		}
		return CommandPattern(argv)
	case "process_session":
		var a struct {
			Action  string   `json:"action"`
			Command []string `json:"command"`
		}
		if json.Unmarshal(args, &a) != nil {
			return ""
		}
		if a.Action == "start" && len(a.Command) > 0 {
			return "start " + CommandPattern(a.Command)
		}
		return a.Action
	}
	return ""
}
