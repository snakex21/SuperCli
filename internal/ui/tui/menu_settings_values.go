package tui

import (
	"fmt"
	"strconv"
	"strings"

	"supercli/internal/agent"
	"supercli/internal/llm"
	"supercli/internal/system/config"
	"supercli/internal/system/uilang"
	"supercli/internal/tools/sandbox"
)

func parseCommandList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ";") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// cycleTri advances a tri-state *bool: nil(default/auto) → true → false → nil.
func cycleTri(p *bool) *bool {
	if p == nil {
		v := true
		return &v
	}
	if *p {
		v := false
		return &v
	}
	return nil
}

// settingToggleKey advances a switch-style knob to its next state and
// applies any live runtime side effect (thinking + cache_prompt keep an
// in-process global in sync so a same-session /model swap honours them).
func settingToggleKey(c *config.TomlConfig, key string) {
	switch key {
	case "show_generation_speed":
		c.ShowGenerationSpeed = cycleTri(c.ShowGenerationSpeed)
	case "update_notify":
		c.UpdateNotify = cycleTri(c.UpdateNotify)
	case "memory":
		c.Memory.Enabled = cycleTri(c.Memory.Enabled)
	case "assistant_edit":
		c.AssistantEdit = cycleTri(c.AssistantEdit)
	case "assistant_edit_model_sees":
		c.AssistantEditModelSees = cycleTri(c.AssistantEditModelSees)
	case "orchestrator":
		c.Orchestrator = cycleTri(c.Orchestrator)
	case "allow_all":
		c.AllowAll = !c.AllowAll
		sandbox.SetUnsandboxed(c.AllowAll)
	case "stable_toolset":
		c.StableToolset = cycleTri(c.StableToolset)
	case "darwin_parallel":
		c.DarwinParallel = cycleTri(c.DarwinParallel)
	case "darwin_auto_merge":
		c.DarwinAutoMerge = cycleTri(c.DarwinAutoMerge)
	case "darwin":
		c.Darwin = cycleTri(c.Darwin)
	case "task_parallel":
		c.TaskParallel = cycleTri(c.TaskParallel)
	case "task_fast_mode", "advisor_fast_mode", "review_fast_mode", "darwin_fast_mode", "consult_fast_mode", "compact_fast_mode":
		field := config.FastModeRoleFields(c)[strings.TrimSuffix(key, "_fast_mode")]
		*field = cycleTri(*field)
	case "draft_verify":
		c.DraftVerify = cycleTri(c.DraftVerify)
	case "noop_gate":
		c.NoopGate = cycleTri(c.NoopGate)
	case "retry_unknown_errors":
		// Off by default: one press turns it on, the next resets it.
		if c.RetryUnknownErrors == nil || !*c.RetryUnknownErrors {
			on := true
			c.RetryUnknownErrors = &on
		} else {
			c.RetryUnknownErrors = nil
		}
	case "preflight_repo":
		c.PreflightRepo = cycleTri(c.PreflightRepo)
	case "cache_prompt":
		c.CachePrompt = cycleTri(c.CachePrompt)
		llm.SetCachePromptDefault(c.CachePrompt)
	case "discard_previous_reasoning":
		c.DiscardPreviousReasoning = cycleTri(c.DiscardPreviousReasoning)
	case "thinking":
		c.Thinking = cycleTri(c.Thinking)
		llm.SetThinkingEnabled(c.Thinking == nil || *c.Thinking)
	case "navigator":
		switch c.Navigator {
		case "":
			c.Navigator = "on"
		case "on":
			c.Navigator = "off"
		default:
			c.Navigator = ""
		}
	}
}

// settingResetKey returns a knob to its default. Tri-state pointer keys
// go to nil so SaveToml drops the line entirely; scalar keys go to the
// zero sentinel that already means "use the built-in default", so a
// future default change in code is never pinned by a stale value.
func settingResetKey(c *config.TomlConfig, key string) {
	if k, ok := config.LimitKnobByKey(key); ok {
		*k.Ptr(c) = 0
		return
	}
	switch key {
	case "cost_currency":
		c.CostCurrency = ""
	case "show_generation_speed":
		c.ShowGenerationSpeed = nil
	case "update_notify":
		c.UpdateNotify = nil
	case "memory":
		c.Memory.Enabled = nil
	case "assistant_edit":
		c.AssistantEdit = nil
	case "assistant_edit_model_sees":
		c.AssistantEditModelSees = nil
	case "orchestrator":
		c.Orchestrator = nil
	case "allow_all":
		c.AllowAll = false
		sandbox.SetUnsandboxed(false)
	case "stable_toolset":
		c.StableToolset = nil
	case "darwin_parallel":
		c.DarwinParallel = nil
	case "darwin_models":
		c.DarwinModels = nil
	case "darwin_judge_model":
		c.DarwinJudgeModel = ""
	case "darwin_pool_size":
		c.DarwinPoolSize = 0
	case "darwin_auto_merge":
		c.DarwinAutoMerge = nil
	case "darwin":
		c.Darwin = nil
	case "task_parallel":
		c.TaskParallel = nil
	case "task_fast_mode", "advisor_fast_mode", "review_fast_mode", "darwin_fast_mode", "consult_fast_mode", "compact_fast_mode":
		*config.FastModeRoleFields(c)[strings.TrimSuffix(key, "_fast_mode")] = nil
	case "cache_prompt":
		c.CachePrompt = nil
		llm.SetCachePromptDefault(nil)
	case "discard_previous_reasoning":
		c.DiscardPreviousReasoning = nil
	case "thinking":
		c.Thinking = nil
		llm.SetThinkingEnabled(true) // built-in default is ON
	case "navigator":
		c.Navigator = ""
	case "memory_briefing_tokens":
		c.MemoryBriefingTokens = 0
	case "context_window":
		c.ContextWindow = 0
	case "prune_protect_tokens":
		c.PruneProtectTokens = 0
	case "task_max_steps":
		c.TaskMaxSteps = 0
	case "task_max_minutes":
		c.TaskMaxMinutes = 0
	case "max_parallel_agents":
		c.MaxParallelAgents = nil
	case "max_parallel_agents_per_provider":
		c.MaxParallelAgentsPerProvider = nil
	case "task_max_tokens":
		c.TaskMaxTokens = 0
	case "task_model":
		c.TaskModel = ""
	case "task_reasoning_effort":
		c.TaskReasoningEffort = ""
	case "advisor_reasoning_effort":
		c.AdvisorReasoningEffort = ""
	case "review_reasoning_effort":
		c.ReviewReasoningEffort = ""
	case "darwin_reasoning_effort":
		c.DarwinReasoningEffort = ""
	case "advisor_model":
		c.AdvisorModel = ""
	case "review_model":
		c.ReviewModel = ""
	case "orchestrator_model":
		c.OrchestratorModel = ""
	case "compact_model":
		c.CompactModel = ""
	case "fallback_models":
		c.FallbackModels = nil
	case "fallback_cooldown_seconds":
		c.FallbackCooldownSeconds = 0
	case "max_retries":
		c.MaxRetries = nil
	case "retry_unknown_errors":
		c.RetryUnknownErrors = nil
	case "requests_per_minute":
		c.RequestsPerMinute = 0
	case "draft_verify":
		c.DraftVerify = nil
	case "noop_gate":
		c.NoopGate = nil
	case "preflight_repo":
		c.PreflightRepo = nil
	case "draft_verify_max_rounds":
		c.DraftVerifyMaxRounds = 0
	case "verify_commands":
		c.VerifyCommands = nil
	}
	// default_model / default_provider and the reset-all row (key == "")
	// are intentionally left untouched.
}

// settingValueSource computes a row's effective value and its source
// label (default / auto / manual / editing).
func (m Model) settingValueSource(r settingRow, c *config.TomlConfig) (value, source string) {
	if k, ok := config.LimitKnobByKey(r.key); ok {
		return m.intDisplay(*k.Ptr(c), m.tr("tui.setting_value.1a9561da73")+strconv.Itoa(k.Default)+")")
	}
	switch r.key {
	case "cost_currency":
		if strings.TrimSpace(c.CostCurrency) == "" {
			return config.EffectiveCostCurrency(*c), "default"
		}
		return config.EffectiveCostCurrency(*c), "manual"
	case "show_generation_speed":
		return m.triDisplay(c.ShowGenerationSpeed, "on")
	case "update_notify":
		return m.triDisplay(c.UpdateNotify, "on")
	case "memory":
		return m.triDisplay(c.Memory.Enabled, "on")
	case "assistant_edit":
		return m.triDisplay(c.AssistantEdit, "off")
	case "assistant_edit_model_sees":
		return m.triDisplay(c.AssistantEditModelSees, "off")
	case "language":
		language := c.Language
		if language == "" {
			language = m.language
		}
		return uilang.Name(language), "manual"
	case "orchestrator":
		if c.Orchestrator == nil {
			return "auto", "default"
		}
		if *c.Orchestrator {
			return m.tr("tui.setting_value.9cdc6c47aa"), "manual"
		}
		return m.tr("tui.setting_value.6497e4b3d7"), "manual"
	case "allow_all":
		if c.AllowAll {
			return m.settingStateDisplay("on"), "manual"
		}
		return m.settingStateDisplay("off"), "default"
	case "stable_toolset":
		return m.triDisplay(c.StableToolset, "on")
	case "discard_previous_reasoning":
		return m.triDisplay(c.DiscardPreviousReasoning, "off")
	case "thinking":
		v := "on"
		if !llm.ThinkingEnabled() {
			v = "off"
		}
		if c.Thinking == nil {
			return m.settingStateDisplay(v), "default"
		}
		return m.settingStateDisplay(v), "manual"
	case "cache_prompt":
		return m.triAutoDisplay(c.CachePrompt, "on", "off")
	case "darwin_parallel":
		return m.triAutoDisplay(c.DarwinParallel, "parallel", "sequential")
	case "darwin_models":
		if len(c.DarwinModels) == 0 {
			return m.tr("tui.setting_value.f5c2d04208"), "default"
		}
		return strings.Join(c.DarwinModels, " ; "), "manual"
	case "darwin_judge_model":
		if strings.TrimSpace(c.DarwinJudgeModel) == "" {
			return m.tr("tui.setting_value.f5c2d04208"), "default"
		}
		return c.DarwinJudgeModel, "manual"
	case "darwin_pool_size":
		return m.intDisplay(c.DarwinPoolSize, m.tr("tui.setting_darwin_pool_size.auto"))
	case "darwin_auto_merge":
		return m.triDisplay(c.DarwinAutoMerge, "off")
	case "darwin":
		return m.triDisplay(c.Darwin, "off")
	case "task_parallel":
		return m.triAutoDisplay(c.TaskParallel, "parallel", "sequential")
	case "task_fast_mode", "advisor_fast_mode", "review_fast_mode", "darwin_fast_mode", "consult_fast_mode", "compact_fast_mode":
		// Unset follows the main chat's per-model fast mode.
		field := *config.FastModeRoleFields(c)[strings.TrimSuffix(r.key, "_fast_mode")]
		if field == nil {
			return m.tr("tui.setting_task_reasoning_effort.inherit"), "default"
		}
		return m.triDisplay(field, "off")
	case "navigator":
		if strings.TrimSpace(c.Navigator) == "" {
			return "auto", "default"
		}
		return m.settingStateDisplay(c.Navigator), "manual"
	case "memory_briefing_tokens":
		return m.intDisplay(c.MemoryBriefingTokens, m.tr("tui.setting_value.63cbdf9d7d"))
	case "context_policy":
		return m.tr("tui.setting_value.4a9cb686d5"), "built-in"
	case "context_window":
		return m.intDisplay(c.ContextWindow, m.tr("tui.setting_value.1a9561da73")+"auto)")
	case "prune_protect_tokens":
		return m.intDisplay(c.PruneProtectTokens, m.tr("tui.setting_value.98f9ec1cd2"))
	case "task_max_steps":
		return m.intDisplay(c.TaskMaxSteps, m.tr("tui.setting_value.5b63281580"))
	case "task_max_minutes":
		return m.intDisplay(c.TaskMaxMinutes, m.tr("tui.setting_value.5b63281580"))
	case "max_parallel_agents":
		if c.MaxParallelAgents == nil || *c.MaxParallelAgents < 0 {
			lim := agent.AutoParallelLimit()
			return fmt.Sprintf(m.tr("tui.setting_value.auto_parallel"), lim.Limit) + " · " + m.autoLimitReasons(lim), "default"
		}
		if *c.MaxParallelAgents == 0 {
			return m.tr("tui.setting_value.unlimited"), "manual"
		}
		return strconv.Itoa(*c.MaxParallelAgents), "manual"
	case "max_parallel_agents_per_provider":
		if len(c.MaxParallelAgentsPerProvider) == 0 {
			return m.tr("tui.setting_value.1a9561da73") + m.tr("tui.setting_value.none") + ")", "default"
		}
		return config.FormatProviderAgentLimits(c.MaxParallelAgentsPerProvider), "manual"
	case "task_max_tokens":
		return m.intDisplay(int(c.TaskMaxTokens), m.tr("tui.setting_value.5b63281580"))
	case "task_model":
		if strings.TrimSpace(c.TaskModel) == "" {
			return m.tr("tui.setting_value.8119d30029"), "default"
		}
		return c.TaskModel, "manual"
	case "task_reasoning_effort", "advisor_reasoning_effort", "review_reasoning_effort", "darwin_reasoning_effort":
		effort := settingTextValue(c, r.key)
		// ⚡ / ⚡✕: the role's fast mode is forced on / off (picked in the
		// same list); nothing = it follows the main chat.
		mark := map[string]string{"on": " ⚡", "off": " ⚡✕"}[roleFastState(c, r.key)]
		if strings.TrimSpace(effort) == "" {
			return m.tr("tui.setting_task_reasoning_effort.inherit") + mark, "default"
		}
		return effort + mark, "manual"
	case "advisor_model":
		if strings.TrimSpace(c.AdvisorModel) == "" {
			return m.tr("tui.setting_value.advisor_default"), "default"
		}
		return c.AdvisorModel, "manual"
	case "review_model":
		if config.ReviewDisabled(*c) {
			return m.tr("tui.setting_value.review_off"), "default"
		}
		return c.ReviewModel, "manual"
	case "orchestrator_model":
		if strings.TrimSpace(c.OrchestratorModel) == "" {
			return m.tr("tui.setting_value.c0d7b51675"), "default"
		}
		return c.OrchestratorModel, "manual"
	case "compact_model":
		if strings.TrimSpace(c.CompactModel) == "" {
			return m.tr("tui.setting_value.f5c2d04208"), "default"
		}
		return c.CompactModel, "manual"
	case "fallback_models":
		if len(c.FallbackModels) == 0 {
			return m.tr("tui.setting_value.1b0ad2a0d6"), "default"
		}
		return strings.Join(c.FallbackModels, " ; "), "manual"
	case "fallback_cooldown_seconds":
		return m.intDisplay(c.FallbackCooldownSeconds, m.tr("tui.setting_value.1a9561da73")+"30)")
	case "max_retries":
		return m.maxRetriesDisplay(c)
	case "retry_unknown_errors":
		return m.triDisplay(c.RetryUnknownErrors, "off")
	case "requests_per_minute":
		return m.intDisplay(c.RequestsPerMinute, m.tr("tui.setting_value.1a9561da73")+m.settingStateDisplay("off")+")")
	case "draft_verify":
		return m.triDisplay(c.DraftVerify, "off")
	case "noop_gate":
		return m.triDisplay(c.NoopGate, "off")
	case "preflight_repo":
		return m.triDisplay(c.PreflightRepo, "on")
	case "draft_verify_max_rounds":
		return m.intDisplay(c.DraftVerifyMaxRounds, m.tr("tui.setting_value.1a9561da73")+"2)")
	case "verify_commands":
		if len(c.VerifyCommands) == 0 {
			return m.tr("tui.setting_value.b050b79da0"), "default"
		}
		return strings.Join(c.VerifyCommands, " ; "), "manual"
	case "default_model":
		return m.notSetIfEmpty(c.DefaultModel), "set via /model"
	case "default_provider":
		return m.notSetIfEmpty(c.DefaultProvider), "set via /providers"
	}
	return "", ""
}

// triDisplay renders a tri-state with a fixed built-in default.
func (m Model) triDisplay(p *bool, def string) (value, source string) {
	if p == nil {
		return m.settingStateDisplay(def), "default"
	}
	if *p {
		return m.settingStateDisplay("on"), "manual"
	}
	return m.settingStateDisplay("off"), "manual"
}

// triAutoDisplay renders a tri-state whose nil means host-dependent auto.
func (m Model) triAutoDisplay(p *bool, on, off string) (value, source string) {
	if p == nil {
		return "auto", "default"
	}
	if *p {
		return m.settingStateDisplay(on), "manual"
	}
	return m.settingStateDisplay(off), "manual"
}

// maxRetriesDisplay shows the effective retry count: "default (5)", a number,
// or the localized unlimited form for -1/"inf".
func (m Model) maxRetriesDisplay(c *config.TomlConfig) (value, source string) {
	n := c.MaxRetriesSetting()
	label := strconv.Itoa(n)
	if n < 0 {
		label = m.tr("tui.setting_max_retries.unlimited")
	}
	if c.MaxRetries == nil {
		return m.tr("tui.setting_value.1a9561da73") + label + ")", "default"
	}
	return label, "manual"
}

func (m Model) intDisplay(v int, def string) (value, source string) {
	if v == 0 {
		return def, "default"
	}
	return strconv.Itoa(v), "manual"
}

// Only known switch states are localized. Provider names, model identifiers
// and user-entered commands pass straight from their own setting branches.
func (m Model) settingStateDisplay(state string) string {
	switch state {
	case "on":
		return m.tr("tui.setting_value.b8d31e8527")
	case "off":
		return m.tr("tui.setting_value.b4dc66dde8")
	case "parallel":
		return m.tr("tui.setting_value.83a00300ad")
	case "sequential":
		return m.tr("tui.setting_value.3ee15b8a77")
	default:
		return state
	}
}

// notSetIfEmpty names a missing startup model/provider in words, not "-".
func (m Model) notSetIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return m.tr("tui.setting_value.notset")
	}
	return s
}

// autoLimitReasons renders the auto worker limit's facts in the UI language
// (one catalog line per reason code, {name} filled from its values).
func (m Model) autoLimitReasons(lim config.AutoLimit) string {
	parts := make([]string, 0, len(lim.Reasons))
	for _, r := range lim.Reasons {
		key := "tui.auto_limit.reason." + r.Code
		text := m.tr(key)
		if text == "" || text == key {
			text = r.Text()
		} else {
			for name, v := range r.Args {
				text = strings.ReplaceAll(text, "{"+name+"}", v)
			}
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "; ")
}
