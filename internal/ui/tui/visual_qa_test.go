package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"supercli/internal/llm"
)

// rawKey matches an i18n key rendered instead of its text ("acct.title",
// "tui.menu_usage.34a04b78fc").
var rawKey = regexp.MustCompile(`\b(acct|tui|setting)\.[a-z_]+(\.[a-z0-9_]+)*\b`)

// Visual QA (TUI): at 80x24 and 60x30 the usage tabs, settings and help show
// no raw keys, keep their columns, and the input box grows with a long line.
func TestVisualQAAtNarrowSizes(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {60, 30}} {
		for _, lang := range []string{"en", "pl"} {
			m := New(Options{Home: t.TempDir(), DataDir: t.TempDir(), Language: lang})
			m.width, m.height = size[0], size[1]
			now := time.Now()
			used := 64.0
			usage := &llm.CodexUsageSnapshot{CapturedAt: &now, RateLimits: []llm.CodexUsageLimit{{ID: "codex",
				Primary: &llm.CodexUsageWindow{WindowSeconds: usageTestPtr(int64(18000)), UsedPercent: &used, ResetsAt: usageTestPtr(now.Add(time.Hour).Unix())}}}}
			m.enterMenu(interactiveMenu{kind: menuUsage, category: 2})
			m.menu.usage = &usageSnapshot{codexAccounts: []llm.CodexAccountUsage{{Label: "personal", LoggedIn: true, Usage: usage}}}
			view := ansi.Strip(m.renderUsageMenu())
			if k := rawKey.FindString(view); k != "" {
				t.Errorf("%dx%d %s: raw key %q in the usage menu", size[0], size[1], lang, k)
			}
			if strings.Contains(view, "Remaining —") || strings.Contains(view, "Pozostało —") {
				t.Errorf("%dx%d %s: remaining not computed from used:\n%s", size[0], size[1], lang, view)
			}
			for _, row := range m.codexUsageRows() {
				if strings.Contains(row.meta, "%") && !strings.Contains(row.meta, "36%") && strings.Contains(row.label, "5") {
					t.Errorf("remaining 36%% missing: %q", row.meta)
				}
			}
			help := wrapKeepingGutters(HelpContentAllFor(lang), size[0])
			for _, line := range strings.Split(help, "\n") {
				if ansi.StringWidth(line) > size[0] {
					t.Errorf("%dx%d %s: help line overflows: %q", size[0], size[1], lang, line)
				}
			}
			// The input box grows for a soft-wrapped line.
			m.input.SetWidth(size[0] - 6)
			m.input.SetValue(strings.Repeat("długiej linii wejściowej ", 8))
			m.fitInputHeight()
			if m.input.Height() < 2 {
				t.Errorf("%dx%d: input box did not grow for a wrapped line (height %d)", size[0], size[1], m.input.Height())
			}
		}
	}
	// /help descriptions continue under the description column.
	line := "  /login          zaloguj się przez ChatGPT (/login <label> dodaje kolejne konto)  ([label])"
	rows := strings.Split(wrapKeepingGutters(line, 60), "\n")
	for _, r := range rows[1:] {
		if !strings.HasPrefix(r, strings.Repeat(" ", 18)) {
			t.Fatalf("help continuation not aligned: %q", rows)
		}
	}
	if got := ellipsizeStart(`C:\Users\ASRock\Desktop\SuperCli\projekt`, 20); !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "projekt") {
		t.Fatalf("path not ellipsized at the start: %q", got)
	}
	if got := truncateHints("Tab działania · Enter wyślij · Ctrl+O pliki · Ctrl+C przerwij", 40); strings.HasSuffix(got, "…") || ansi.StringWidth(got) > 40 {
		t.Fatalf("hints cut mid-word: %q", got)
	}
}

func TestTTFTUsesTheLocaleDecimalSeparator(t *testing.T) {
	if got := localDecimal("pl", fmt.Sprintf(textFor("pl", "tui.menu_usage.3689bd94c8"), 0.8)); !strings.Contains(got, "0,80 s") {
		t.Fatalf("pl TTFT = %q", got)
	}
	if got := localDecimal("en", fmt.Sprintf(textFor("en", "tui.menu_usage.3689bd94c8"), 0.8)); !strings.Contains(got, "0.80") {
		t.Fatalf("en TTFT = %q", got)
	}
	for _, lang := range []string{"bg", "fi", "tr", "hu", "el"} {
		if textFor(lang, "tui.usage.purpose.main") == textFor("en", "tui.usage.purpose.main") {
			t.Errorf("%s: purpose name not translated", lang)
		}
	}
}
