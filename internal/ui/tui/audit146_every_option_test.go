package tui

// audit-146: a generated "every option" test for the TUI. It walks the
// TUI's own registries — the /settings rows (settingsRowsFor), the slash
// commands (HelpContentEntries) and the action centre (commonActionsEN) —
// and fails for an entry that cannot be reached, changed, kept or read in
// every one of the 27 languages. A new entry is covered automatically.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"supercli/internal/system/config"
	"supercli/internal/system/uilang"
)

// audit146TUIText is typed into a text/number row; unlisted rows get "3".
var audit146TUIText = map[string]string{
	"cost_currency":                    "EUR",
	"task_model":                       "echo/echo-test",
	"advisor_model":                    "echo/echo-test",
	"review_model":                     "echo/echo-test",
	"orchestrator_model":               "echo/echo-test",
	"compact_model":                    "echo/echo-test",
	"darwin_models":                    "echo/echo-test",
	"darwin_judge_model":               "echo/echo-test",
	"fallback_models":                  "echo/echo-test",
	"verify_commands":                  "go vet ./...",
	"max_parallel_agents_per_provider": "echo=1",
	"task_reasoning_effort":            "high",
	"advisor_reasoning_effort":         "high",
	"review_reasoning_effort":          "high",
	"darwin_reasoning_effort":          "high",
}

func audit146Catalog(t *testing.T, code string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "system", "uilang", "catalogs", code+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]string
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// translated reports whether a text shown in language is really in that
// language: not a raw key, and not the English fallback of a missing entry
// (an identical word is fine when the catalog itself says so).
func audit146Translated(text, english string, catalog map[string]bool) bool {
	if strings.TrimSpace(text) == "" || strings.HasPrefix(text, "tui.") {
		return false
	}
	return text != english || catalog[text]
}

func audit146Values(c map[string]string) map[string]bool {
	out := make(map[string]bool, len(c))
	for _, v := range c {
		out[v] = true
	}
	return out
}

func TestAudit146EveryTUISettingTranslated(t *testing.T) {
	english := englishSettingsRows()
	for _, lang := range uilang.Languages() {
		if lang.Code == uilang.English {
			continue
		}
		values := audit146Values(audit146Catalog(t, lang.Code))
		for i, row := range settingsRowsFor(lang.Code) {
			if !audit146Translated(row.label, english[i].label, values) {
				t.Errorf("%s %q: label untranslated: %q", lang.Code, row.key, row.label)
			}
			if !audit146Translated(row.desc, english[i].desc, values) && !strings.Contains(row.desc, "ISO 4217") {
				t.Errorf("%s %q: description untranslated: %q", lang.Code, row.key, row.desc)
			}
		}
	}
}

func TestAudit146EveryTUISettingReachableChangeablePersistent(t *testing.T) {
	for _, row := range englishSettingsRows() {
		if row.key == "" || row.kind == setLanguage {
			continue // reset-all and the language picker have their own tests
		}
		row := row
		t.Run(row.key, func(t *testing.T) {
			m, dir := audit130SettingsModel(t, "pl")
			m = audit130OpenSettingsByTyping(t, m)
			m = audit130MoveToSetting(t, m, row.key)
			plLabel := ""
			for _, r := range m.localizedSettingsRows() {
				if r.key == row.key {
					plLabel = r.label
				}
			}
			before := ansi.Strip(m.View())
			label := []rune(plLabel)
			if len(label) > 14 {
				label = label[:14]
			}
			line := audit146LineOf(before, string(label))
			if line < 0 {
				t.Fatalf("row %q (%q) not rendered:\n%s", row.key, plLabel, before)
			}
			if row.kind == setReadonly {
				return
			}
			cfgBefore, _ := config.LoadToml(m.settingsGlobalPath())
			valueBefore, sourceBefore := m.settingValueSource(row, &cfgBefore)
			_, rolePicker := roleFastKey[row.key]
			switch {
			case row.kind == setTriState || row.kind == setNavigator:
				m = audit130Keys(m, audit130Enter)
			case rolePicker:
				// A role's thinking: a list (levels, then "Tryb szybki").
				m = audit130Keys(m, audit130Enter)
				for i := 0; i < 5; i++ {
					m = audit130Keys(m, tea.KeyMsg{Type: tea.KeyDown})
				}
				m = audit130Keys(m, audit130Enter)
			default:
				text := audit146TUIText[row.key]
				if text == "" {
					text = "3"
				}
				m = audit130Keys(m, audit130Enter)
				for i := 0; i < 80; i++ {
					m = audit130Keys(m, tea.KeyMsg{Type: tea.KeyBackspace})
				}
				m = audit130Keys(m, audit130Runes(text), audit130Enter)
			}
			if m.menu.editing {
				t.Fatalf("edit of %q was not accepted (buffer %q, error %q)", row.key, m.menu.editBuf, m.menu.formErr)
			}
			cfgAfter, err := config.LoadToml(m.settingsGlobalPath())
			if err != nil {
				t.Fatal(err)
			}
			valueAfter, source := m.settingValueSource(row, &cfgAfter)
			if (valueAfter == valueBefore && source == sourceBefore) || source != "manual" {
				t.Fatalf("%q not changed: %q -> %q (%s)", row.key, valueBefore, valueAfter, source)
			}
			after := ansi.Strip(m.View())
			if got := audit146LineOf(after, string(label)); got != line || strings.Count(after, "\n") != strings.Count(before, "\n") {
				t.Errorf("%q: layout moved: row line %d -> %d, %d -> %d lines", row.key, line, got, strings.Count(before, "\n"), strings.Count(after, "\n"))
			}
			// A restart (new model on the same folders) shows the saved value.
			fresh := New(Options{Home: dir, DataDir: dir, Language: "pl"})
			cfgFresh, _ := config.LoadToml(fresh.settingsGlobalPath())
			if v, _ := fresh.settingValueSource(row, &cfgFresh); v != valueAfter {
				t.Errorf("%q after restart = %q, want %q", row.key, v, valueAfter)
			}
		})
	}
}

func audit146LineOf(view, text string) int {
	for i, l := range strings.Split(view, "\n") {
		if strings.Contains(l, text) {
			return i
		}
	}
	return -1
}

// Every slash command is described in every language, offered by the
// autocomplete, listed in /help all and handled by something.
func TestAudit146EverySlashCommandReachableAndTranslated(t *testing.T) {
	handled := audit146HandledCommands(t)
	for _, e := range HelpContentEntries() {
		if !handled[e.Name] {
			t.Errorf("/%s is listed but nothing handles it", e.Name)
		}
		for _, lang := range uilang.Languages() {
			values := audit146Values(audit146Catalog(t, lang.Code))
			desc := localizedCommandDescription(lang.Code, e.Name, "")
			if desc == "" || (lang.Code != uilang.English && !audit146Translated(desc, e.Desc, values)) {
				t.Errorf("/%s: description untranslated in %s: %q", e.Name, lang.Code, desc)
			}
			found := false
			for _, item := range buildSlashItems(nil, lang.Code) {
				found = found || item.Label == "/"+e.Name
			}
			if !found {
				t.Errorf("/%s missing from the %s autocomplete", e.Name, lang.Code)
			}
			if !strings.Contains(HelpContentAllFor(lang.Code), "/"+e.Name+" ") {
				t.Errorf("/%s missing from /help all in %s", e.Name, lang.Code)
			}
		}
	}
}

// audit146HandledCommands collects the command names something handles:
// the TUI dispatcher and builtins, and the handlers the app wires in.
func audit146HandledCommands(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`cmd\.Name == "([a-z-]+)"`),
		regexp.MustCompile(`case ((?:"[a-z-]+",?\s*)+):`),
		regexp.MustCompile(`\["([a-z-]+)"\]\s*=`),
		regexp.MustCompile(`^\s*"([a-z-]+)":\s`),
	}
	quoted := regexp.MustCompile(`"([a-z-]+)"`)
	for _, dir := range []string{".", filepath.Join("..", "..", "app")} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			base := filepath.Base(f)
			if dir == "." && base != "model_slash.go" && base != "cmd_slash_handlers.go" {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(b), "\n") {
				for _, p := range patterns {
					for _, m := range p.FindAllStringSubmatch(line, -1) {
						for _, q := range quoted.FindAllStringSubmatch(`"`+strings.Trim(m[1], `"`)+`"`+m[0], -1) {
							out[q[1]] = true
						}
					}
				}
			}
		}
	}
	if len(out) < 20 {
		t.Fatalf("found only %d handled command names; the scan is broken", len(out))
	}
	return out
}

// Every action-centre entry has a translated title and description in
// every language and is wired in selectAction.
func TestAudit146EveryActionEntryReachableAndTranslated(t *testing.T) {
	src, err := os.ReadFile("actions_select.go")
	if err != nil {
		t.Fatal(err)
	}
	cases := regexp.MustCompile(`case ((?:"[a-z-]+",?\s*)+):`).FindAllStringSubmatch(string(src), -1)
	wired := map[string]bool{}
	for _, c := range cases {
		for _, q := range regexp.MustCompile(`"([a-z-]+)"`).FindAllStringSubmatch(c[1], -1) {
			wired[q[1]] = true
		}
	}
	english := audit146Catalog(t, uilang.English)
	for _, a := range commonActionsEN {
		if !wired[a.id] {
			t.Errorf("action %q is listed but selectAction does nothing for it", a.id)
		}
		for _, lang := range uilang.Languages() {
			c := audit146Catalog(t, lang.Code)
			values := audit146Values(c)
			for _, key := range []string{a.group, a.title, a.desc} {
				text := textFor(lang.Code, key)
				if text == key || (lang.Code != uilang.English && !audit146Translated(text, english[key], values)) {
					t.Errorf("action %q: %s untranslated in %s: %q", a.id, key, lang.Code, text)
				}
			}
		}
		m := New(Options{Home: t.TempDir(), DataDir: t.TempDir(), Language: "de"})
		found := false
		for _, r := range m.actionRows() {
			found = found || r.id == a.id
		}
		if !found {
			t.Errorf("action %q not rendered in the action centre", a.id)
		}
	}
}
