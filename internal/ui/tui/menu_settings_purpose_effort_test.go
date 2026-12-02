package tui

import (
	"supercli/internal/llm"
	"testing"
)

// A role's thinking is picked from a list (levels, then the role's fast
// mode); it never changes the main model's global effort.
func TestSettingsPurposeReasoningEffort(t *testing.T) {
	initial := llm.ReasoningEffort()
	for _, key := range []string{"task_reasoning_effort", "advisor_reasoning_effort", "review_reasoning_effort", "darwin_reasoning_effort"} {
		t.Run(key, func(t *testing.T) {
			m := newSettingsModel(t, key+" = \"low\"\nreasoning_effort = \"medium\"\n")
			m = cursorForKey(m, key)
			next, _ := m.settingsEnter()
			m = next.(Model)
			if m.menu.kind != menuRoleEffort || roleEffortLevels[m.menu.cursor] != "low" {
				t.Fatalf("list opened on %v cursor %d", m.menu.kind, m.menu.cursor)
			}
			for i, want := range roleEffortLevels {
				m = cursorForKey(m, key)
				next, _ = m.settingsEnter()
				m = next.(Model)
				m.menu.cursor = i
				next, _ = m.selectRoleEffort()
				m = next.(Model)
				got := loadCfg(t, m)
				if settingTextValue(&got, key) != want || got.ReasoningEffort != "medium" {
					t.Fatalf("effort %q roundtrip: saved %q, global %q", want, settingTextValue(&got, key), got.ReasoningEffort)
				}
			}
		})
	}
	if llm.ReasoningEffort() != initial {
		t.Fatal("editor changed global")
	}
}
