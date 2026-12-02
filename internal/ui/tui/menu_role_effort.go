package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/system/config"
)

// A role's thinking row in /settings (workers, advisor, review, Darwin)
// opens this picker: the thinking levels, then a "Tryb szybki" section with
// the role's fast mode (jak główny / włączony / wyłączony) - the same layout
// as the main model's reasoning menu.

// roleFastKey maps a role's thinking key to its fast-mode key.
var roleFastKey = map[string]string{
	"task_reasoning_effort":    "task_fast_mode",
	"advisor_reasoning_effort": "advisor_fast_mode",
	"review_reasoning_effort":  "review_fast_mode",
	"darwin_reasoning_effort":  "darwin_fast_mode",
}

type roleEffortOption struct {
	label string
	level string // thinking level ("" = inherit) when fast == ""
	fast  string // "default" | "on" | "off" for the fast-mode entries
}

var roleEffortLevels = []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"}

func (m Model) roleEffortOptions() []roleEffortOption {
	all := m.allLocalizedReasoningMenuOptions()
	var out []roleEffortOption
	for _, level := range roleEffortLevels {
		label := m.tr("tui.setting_task_reasoning_effort.inherit")
		for _, o := range all {
			if level != "" && o.Value == level {
				label = o.Label
			}
		}
		out = append(out, roleEffortOption{label: label, level: level})
	}
	for _, state := range []string{"default", "on", "off"} {
		key := map[string]string{"default": "tui.fast.option_inherit", "on": "tui.fast.option_on", "off": "tui.fast.option_off"}[state]
		out = append(out, roleEffortOption{label: m.tr(key), fast: state})
	}
	return out
}

func roleFastState(c *config.TomlConfig, effortKey string) string {
	fastKey, ok := roleFastKey[effortKey]
	if !ok || c == nil {
		return ""
	}
	v := *config.FastModeRoleFields(c)[strings.TrimSuffix(fastKey, "_fast_mode")]
	switch {
	case v == nil:
		return "default"
	case *v:
		return "on"
	default:
		return "off"
	}
}

func (m Model) openRoleEffortMenu(effortKey string) (tea.Model, tea.Cmd) {
	cur := settingTextValue(m.menu.settingsCfg, effortKey)
	cursor := 0
	for i, level := range roleEffortLevels {
		if level == cur {
			cursor = i
		}
	}
	m.enterMenu(interactiveMenu{kind: menuRoleEffort, cursor: cursor, editName: effortKey, settingsCfg: m.menu.settingsCfg})
	return m, nil
}

func (m Model) selectRoleEffort() (tea.Model, tea.Cmd) {
	opts := m.roleEffortOptions()
	opt := opts[minInt(m.menu.cursor, len(opts)-1)]
	effortKey := m.menu.editName
	next, cmd := m.settingsApply(func(c *config.TomlConfig) {
		if opt.fast != "" {
			field := config.FastModeRoleFields(c)[strings.TrimSuffix(roleFastKey[effortKey], "_fast_mode")]
			switch opt.fast {
			case "on":
				v := true
				*field = &v
			case "off":
				v := false
				*field = &v
			default:
				*field = nil
			}
			return
		}
		switch effortKey {
		case "task_reasoning_effort":
			c.TaskReasoningEffort = opt.level
		case "advisor_reasoning_effort":
			c.AdvisorReasoningEffort = opt.level
		case "review_reasoning_effort":
			c.ReviewReasoningEffort = opt.level
		case "darwin_reasoning_effort":
			c.DarwinReasoningEffort = opt.level
		}
	})
	nm := next.(Model)
	if nm.menu.formErr != "" {
		return nm, cmd
	}
	saved := nm.menu.settingsCfg
	back, _ := nm.backMenu()
	bm := back.(Model)
	bm.menu.settingsCfg = saved
	return bm, cmd
}

func (m Model) renderRoleEffortMenu() string {
	cfg := m.menu.settingsCfg
	if cfg == nil {
		c, _ := config.LoadToml(m.settingsGlobalPath())
		cfg = &c
	}
	effortKey := m.menu.editName
	title := effortKey
	for _, r := range settingsRowsFor(m.language) {
		if r.key == effortKey {
			title = r.label
		}
	}
	cur := settingTextValue(cfg, effortKey)
	fast := roleFastState(cfg, effortKey)
	page := menuPage{title: title, footer: m.tr("tui.menu_reasoning.5c07cbff09")}
	opts := m.roleEffortOptions()
	for _, o := range opts {
		badge := ""
		if (o.fast == "" && o.level == cur) || (o.fast != "" && o.fast == fast) {
			badge = m.tr("tui.menu_models_render.a1922b55b9")
		}
		page.items = append(page.items, menuListItem{label: o.label, badge: badge})
	}
	if len(opts) > 0 {
		o := opts[minInt(m.menu.cursor, len(opts)-1)]
		page.detailTitle = o.label
		if o.fast != "" {
			page.detail = []string{m.tr("tui.setting_task_fast_mode.desc")}
		} else {
			page.detail = []string{m.tr("tui.setting_task_reasoning_effort.desc")}
		}
	}
	return m.renderMenuPage(page)
}
