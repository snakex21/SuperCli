package tui

import (
	"strings"
	"testing"

	"supercli/internal/llm"
)

// /settings: a role's thinking row opens a list with the levels and, under
// them, a "Tryb szybki" section (jak główny / włączony / wyłączony) - the
// role's fast mode has no row of its own. Picking a fast entry saves the
// role's key and applies it to the next request.
func TestRoleEffortMenuHasFastSection(t *testing.T) {
	m := newSettingsModel(t, "")
	m.language = "pl"
	for _, r := range settingsRowsFor(m.language) {
		for _, key := range []string{"task_fast_mode", "advisor_fast_mode", "review_fast_mode", "darwin_fast_mode"} {
			if r.key == key {
				t.Fatalf("%s still has a row of its own", key)
			}
		}
	}
	t.Cleanup(func() { llm.SetCodexFastRoles(nil) })
	for _, effortKey := range []string{"task_reasoning_effort", "advisor_reasoning_effort", "review_reasoning_effort", "darwin_reasoning_effort"} {
		m = cursorForKey(m, effortKey)
		next, _ := m.settingsEnter()
		sub := next.(Model)
		if sub.menu.kind != menuRoleEffort || sub.menu.editName != effortKey {
			t.Fatalf("%s: enter opened %v", effortKey, sub.menu.kind)
		}
		opts := sub.roleEffortOptions()
		if len(opts) != 11 || opts[8].label != "Tryb szybki: jak główny" || opts[9].label != "Tryb szybki: włączony" || opts[10].label != "Tryb szybki: wyłączony" {
			t.Fatalf("%s options: %+v", effortKey, opts)
		}
		if !strings.Contains(sub.renderRoleEffortMenu(), "Tryb szybki: włączony") {
			t.Fatalf("%s: the fast section is not rendered", effortKey)
		}
		sub.menu.cursor = 9 // włączony
		next, _ = sub.selectRoleEffort()
		back := next.(Model)
		if back.menu.kind != menuSettings {
			t.Fatalf("%s: did not return to settings", effortKey)
		}
		cfg := loadCfg(t, back)
		role := strings.TrimSuffix(roleFastKey[effortKey], "_fast_mode")
		if v := map[string]*bool{"task": cfg.TaskFastMode, "advisor": cfg.AdvisorFastMode, "review": cfg.ReviewFastMode, "darwin": cfg.DarwinFastMode}[role]; v == nil || !*v {
			t.Fatalf("%s: fast mode not saved on: %v", effortKey, v)
		}
		back = cursorForKey(back, effortKey)
		if value, _ := back.settingValueSource(back.localizedSettingsRows()[back.menu.cursor], back.menu.settingsCfg); !strings.HasSuffix(value, "⚡") {
			t.Fatalf("%s row value %q lacks ⚡", effortKey, value)
		}
		// Off from the same list; a level pick keeps the fast choice.
		next, _ = back.settingsEnter()
		sub = next.(Model)
		sub.menu.cursor = 10
		next, _ = sub.selectRoleEffort()
		back = next.(Model)
		next, _ = cursorForKey(back, effortKey).settingsEnter()
		sub = next.(Model)
		sub.menu.cursor = 5 // high
		next, _ = sub.selectRoleEffort()
		m = next.(Model)
		cfg = loadCfg(t, m)
		v := map[string]*bool{"task": cfg.TaskFastMode, "advisor": cfg.AdvisorFastMode, "review": cfg.ReviewFastMode, "darwin": cfg.DarwinFastMode}[role]
		if v == nil || *v || settingTextValue(&cfg, effortKey) != "high" {
			t.Fatalf("%s: off/high not saved: fast=%v level=%q", effortKey, v, settingTextValue(&cfg, effortKey))
		}
	}
}
