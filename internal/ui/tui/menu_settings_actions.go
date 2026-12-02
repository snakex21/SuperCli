package tui

import (
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/account/fx"
	"supercli/internal/agent"
	"supercli/internal/llm"
	"supercli/internal/system/config"
)

func (m Model) openSettingsMenu() (tea.Model, tea.Cmd) {
	cfg, _ := config.LoadToml(m.settingsGlobalPath())
	m.enterMenu(interactiveMenu{kind: menuSettings, settingsCfg: &cfg})
	return m, nil
}

// settingsApply loads the config fresh from disk, applies mutate, and
// saves it back. Loading fresh each time keeps provider entries and API
// keys intact even if another surface changed them, and matches how
// /think and /orchestrator write — load, modify one key, save the whole
// struct (nil pointers are omitted, so a reset truly drops the key).
func (m Model) settingsApply(mutate func(*config.TomlConfig)) (tea.Model, tea.Cmd) {
	path := m.settingsGlobalPath()
	cfg, err := config.LoadToml(path)
	if err != nil {
		m.menu.formErr = err.Error()
		return m, nil
	}
	previousCurrency := config.EffectiveCostCurrency(cfg)
	mutate(&cfg)
	if err := config.SaveToml(path, cfg); err != nil {
		m.menu.formErr = err.Error()
		return m, nil
	}
	llm.SetDiscardPreviousReasoning(cfg.DiscardPreviousReasoning != nil && *cfg.DiscardPreviousReasoning)
	// max_retries / retry_unknown_errors / requests_per_minute apply to the
	// next request, no restart needed.
	config.ApplyRetryGlobals(cfg)
	config.ApplyCodexFastRoles(cfg)
	agent.ApplyLimits(cfg) // work limits apply to the next check
	m.menu.settingsCfg = &cfg
	m.menu.formErr = ""
	m.applyGenerationSpeedPreference(cfg.ShowGenerationSpeed)
	if currency := config.EffectiveCostCurrency(cfg); currency != previousCurrency && currency != "USD" {
		return m, m.refreshUsageRates(cfg)
	}
	return m, nil
}

// settingsEnter acts on the selected row: toggle a switch, start editing
// a number, run the reset-all action, or ignore a read-only row.
func (m Model) settingsEnter() (tea.Model, tea.Cmd) {
	rows := m.localizedSettingsRows()
	r := rows[minInt(m.menu.cursor, len(rows)-1)]
	switch r.kind {
	case setReadonly:
		switch r.key {
		case "default_model":
			return m.openModelsMenu()
		case "default_provider":
			return m.openProvidersMenu()
		case "context_policy":
			return m.dispatchVisualCommand("context", "")
		}
		return m, nil
	case setResetAll:
		return m.settingsApply(func(c *config.TomlConfig) {
			for _, rr := range settingsRowsFor(m.language) {
				settingResetKey(c, rr.key)
			}
		})
	case setLanguage:
		return m.openLanguageMenu()
	case setInt:
		m.menu.editing = true
		m.menu.editBuf = ""
		return m, nil
	case setText:
		if _, ok := roleFastKey[r.key]; ok {
			// A role's thinking: levels and its fast mode, picked from a
			// list like the main model's reasoning menu.
			return m.openRoleEffortMenu(r.key)
		}
		m.menu.editing = true
		m.menu.editBuf = settingTextValue(m.menu.settingsCfg, r.key)
		return m, nil
	default: // setTriState, setNavigator
		return m.settingsApply(func(c *config.TomlConfig) { settingToggleKey(c, r.key) })
	}
}

// settingsResetCurrent clears the selected row's key back to its default
// (removes the key / sets the zero sentinel). The reset-all row resets
// everything.
func (m Model) settingsResetCurrent() (tea.Model, tea.Cmd) {
	rows := m.localizedSettingsRows()
	r := rows[minInt(m.menu.cursor, len(rows)-1)]
	if r.kind == setResetAll {
		return m.settingsApply(func(c *config.TomlConfig) {
			for _, rr := range settingsRowsFor(m.language) {
				settingResetKey(c, rr.key)
			}
		})
	}
	if r.key == "" {
		return m, nil
	}
	return m.settingsApply(func(c *config.TomlConfig) { settingResetKey(c, r.key) })
}

// settingsEditKey handles keystrokes while a knob is being edited. Int
// rows accept digits only; text rows accept any printable rune. Both
// share esc=cancel, enter=commit, backspace=delete.
func (m Model) settingsEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	rows := m.localizedSettingsRows()
	r := rows[minInt(m.menu.cursor, len(rows)-1)]
	isText := r.kind == setText
	switch msg.String() {
	case "esc":
		m.menu.editing = false
		m.menu.editBuf = ""
		return m, nil
	case "enter":
		if isText {
			return m.settingsCommitText()
		}
		return m.settingsCommitInt()
	case "backspace", "ctrl+h":
		if len(m.menu.editBuf) > 0 {
			// Trim a whole rune, not a byte, so multi-byte input
			// (e.g. a pasted em-dash) deletes cleanly.
			runes := []rune(m.menu.editBuf)
			m.menu.editBuf = string(runes[:len(runes)-1])
		}
		return m, nil
	}
	for _, ch := range msg.Runes {
		if isText {
			m.menu.editBuf += string(ch)
		} else if ch >= '0' && ch <= '9' {
			m.menu.editBuf += string(ch)
		}
	}
	return m, nil
}

// settingsCommitInt parses the edit buffer and writes the number.
func (m Model) settingsCommitInt() (tea.Model, tea.Cmd) {
	rows := m.localizedSettingsRows()
	r := rows[minInt(m.menu.cursor, len(rows)-1)]
	buf := m.menu.editBuf
	m.menu.editing = false
	m.menu.editBuf = ""
	if buf == "" {
		return m, nil
	}
	n, err := strconv.Atoi(buf)
	if err != nil || n < 0 {
		return m, nil
	}
	if k, ok := config.LimitKnobByKey(r.key); ok {
		if k.Max > 0 && n > k.Max {
			n = k.Max
		}
		return m.settingsApply(func(c *config.TomlConfig) { *k.Ptr(c) = n })
	}
	return m.settingsApply(func(c *config.TomlConfig) {
		switch r.key {
		case "memory_briefing_tokens":
			c.MemoryBriefingTokens = n
		case "context_window":
			c.ContextWindow = n
		case "prune_protect_tokens":
			c.PruneProtectTokens = n
		case "task_max_steps":
			c.TaskMaxSteps = n
		case "task_max_minutes":
			c.TaskMaxMinutes = n
		case "task_max_tokens":
			c.TaskMaxTokens = int64(n)
		case "fallback_cooldown_seconds":
			c.FallbackCooldownSeconds = n
		case "requests_per_minute":
			c.RequestsPerMinute = n
		case "draft_verify_max_rounds":
			c.DraftVerifyMaxRounds = n
		case "darwin_pool_size":
			c.DarwinPoolSize = n // 0 = model decides; above 10 runs 10 and says so
		}
	})
}

// settingTextValue returns the current raw editable string for a text
// knob, so entering edit mode preloads the existing value rather than a
// blank line. List knobs render as their semicolon-joined form.
func settingTextValue(c *config.TomlConfig, key string) string {
	if c == nil {
		return ""
	}
	switch key {
	case "cost_currency":
		return config.EffectiveCostCurrency(*c)
	case "task_model":
		return c.TaskModel
	case "max_parallel_agents":
		if c.MaxParallelAgents == nil {
			return ""
		}
		return strconv.Itoa(*c.MaxParallelAgents)
	case "max_parallel_agents_per_provider":
		return config.FormatProviderAgentLimits(c.MaxParallelAgentsPerProvider)
	case "task_reasoning_effort":
		return c.TaskReasoningEffort
	case "advisor_reasoning_effort":
		return c.AdvisorReasoningEffort
	case "review_reasoning_effort":
		return c.ReviewReasoningEffort
	case "darwin_reasoning_effort":
		return c.DarwinReasoningEffort
	case "advisor_model":
		return c.AdvisorModel
	case "review_model":
		return c.ReviewModel
	case "darwin_judge_model":
		return c.DarwinJudgeModel
	case "darwin_models":
		return strings.Join(c.DarwinModels, " ; ")
	case "orchestrator_model":
		return c.OrchestratorModel
	case "compact_model":
		return c.CompactModel
	case "verify_commands":
		return strings.Join(c.VerifyCommands, " ; ")
	case "fallback_models":
		return strings.Join(c.FallbackModels, " ; ")
	case "max_retries":
		if c.MaxRetries == nil {
			return ""
		}
		return strconv.Itoa(c.MaxRetriesSetting())
	}
	return ""
}

// settingsCommitText writes the edited string knob. An empty (or
// whitespace-only) buffer clears the knob back to its default, matching
// the "reset" semantics of the other kinds.
func (m Model) settingsCommitText() (tea.Model, tea.Cmd) {
	rows := m.localizedSettingsRows()
	r := rows[minInt(m.menu.cursor, len(rows)-1)]
	buf := strings.TrimSpace(m.menu.editBuf)
	if r.key == "task_reasoning_effort" || r.key == "advisor_reasoning_effort" || r.key == "review_reasoning_effort" || r.key == "darwin_reasoning_effort" {
		buf = strings.ToLower(buf)
		if buf == "default" {
			buf = ""
		}
		if err := llm.ValidateReasoningEffort(buf); err != nil {
			m.menu.formErr = err.Error()
			return m, nil
		}
	}
	var maxRetries any
	if r.key == "max_retries" {
		v, err := config.MaxRetriesTOMLValue(buf)
		if err != nil {
			m.menu.formErr = m.tr("tui.setting_max_retries.invalid")
			return m, nil
		}
		maxRetries = v
	}
	var parallelAgents *int
	var providerAgents map[string]int
	if r.key == "max_parallel_agents" {
		v, err := config.ParseMaxParallelAgents(buf)
		if err != nil {
			m.menu.formErr = err.Error()
			return m, nil
		}
		parallelAgents = v
	}
	if r.key == "max_parallel_agents_per_provider" {
		v, err := config.ParseProviderAgentLimits(buf)
		if err != nil {
			m.menu.formErr = err.Error()
			return m, nil
		}
		providerAgents = v
	}
	if r.key == "cost_currency" && buf != "" {
		code, err := fx.NormalizeCurrency(buf)
		if err != nil {
			m.menu.formErr = err.Error()
			return m, nil
		}
		buf = code
	}
	m.menu.editing = false
	m.menu.editBuf = ""
	return m.settingsApply(func(c *config.TomlConfig) {
		switch r.key {
		case "cost_currency":
			c.CostCurrency = buf
		case "task_model":
			c.TaskModel = buf
		case "task_reasoning_effort":
			c.TaskReasoningEffort = buf
		case "advisor_reasoning_effort":
			c.AdvisorReasoningEffort = buf
		case "review_reasoning_effort":
			c.ReviewReasoningEffort = buf
		case "darwin_reasoning_effort":
			c.DarwinReasoningEffort = buf
		case "advisor_model":
			c.AdvisorModel = buf
		case "review_model":
			c.ReviewModel = buf
		case "darwin_judge_model":
			c.DarwinJudgeModel = buf
		case "darwin_models":
			c.DarwinModels = parseCommandList(buf)
		case "orchestrator_model":
			c.OrchestratorModel = buf
		case "compact_model":
			c.CompactModel = buf
		case "verify_commands":
			c.VerifyCommands = parseCommandList(buf)
		case "fallback_models":
			c.FallbackModels = parseCommandList(buf)
		case "max_retries":
			c.MaxRetries = maxRetries
		case "max_parallel_agents":
			c.MaxParallelAgents = parallelAgents
		case "max_parallel_agents_per_provider":
			c.MaxParallelAgentsPerProvider = providerAgents
		}
	})
}

// parseCommandList splits a semicolon-separated edit buffer into a
// trimmed command list, dropping empty entries. An empty input yields a
// nil slice so SaveToml omits the key entirely (= built-in default).
