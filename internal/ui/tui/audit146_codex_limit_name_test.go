package tui

import (
	"strings"
	"testing"
	"time"

	"supercli/internal/llm"
)

// audit-146 D8: every ChatGPT usage window read "codex · 5 h window" while
// Claude's read "5 h window": the limit id was shown even when the account
// has only that one limit. It is named only when there are several.
func TestAudit146CodexUsageNamesLimitOnlyWhenSeveral(t *testing.T) {
	now := time.Now()
	used := 35.0
	window := func() *llm.CodexUsageWindow {
		return &llm.CodexUsageWindow{WindowSeconds: usageTestPtr(int64(18000)), UsedPercent: &used, ResetsAt: usageTestPtr(now.Add(time.Hour).Unix())}
	}
	labels := func(limits []llm.CodexUsageLimit) string {
		m := New(Options{Home: t.TempDir(), DataDir: t.TempDir(), Language: "en"})
		m.width, m.height = 120, 40
		m.enterMenu(interactiveMenu{kind: menuUsage, category: 2})
		m.menu.usage = &usageSnapshot{codexAccounts: []llm.CodexAccountUsage{{Label: "default", LoggedIn: true,
			Usage: &llm.CodexUsageSnapshot{CapturedAt: &now, RateLimits: limits}}}}
		var out []string
		for _, row := range m.codexUsageRows() {
			out = append(out, row.label)
		}
		return strings.Join(out, "|")
	}
	one := labels([]llm.CodexUsageLimit{{ID: "codex", Primary: window()}})
	if strings.Contains(one, "codex ·") {
		t.Errorf("single limit is named: %q", one)
	}
	two := labels([]llm.CodexUsageLimit{{ID: "codex", Primary: window()}, {ID: "codex_mini", Primary: window()}})
	if !strings.Contains(two, "codex · ") || !strings.Contains(two, "codex_mini · ") {
		t.Errorf("several limits are not told apart: %q", two)
	}
}
