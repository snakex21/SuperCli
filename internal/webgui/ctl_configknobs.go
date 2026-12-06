package webgui

import (
	"strconv"
	"strings"
	"time"

	"supercli/internal/agent"
	"supercli/internal/llm"
	"supercli/internal/system/config"
)

// This file is the web counterpart of the TUI /settings panel
// (internal/ui/tui/settings.go): the same ordered knob list over the
// same global config.toml, with the same tri-state / int / text
// semantics and the same live side effects (thinking, cache_prompt).
// Kept in sync by hand; both surfaces read the file fresh on every
// request so neither can clobber the other's writes.

// knobKind classifies how a knob is edited, mirroring settingKind in
// the TUI. The wire values are strings so the front-end can switch on
// them without magic numbers.
const (
	knobTri      = "tri"      // default → on → off ("default" resets)
	knobTriAuto  = "tri_auto" // like tri but nil means host-dependent auto
	knobNav      = "nav"      // navigator: auto/on/off
	knobInt      = "int"      // integer, 0/empty = built-in default
	knobText     = "text"     // free text, empty = built-in default
	knobCurrency = "currency" // supported ISO currency code; default USD
	knobReadonly = "readonly" // display only
)

// knobView is one row of the settings panel as sent to the browser.
type knobView struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Desc        string `json:"desc"`
	Kind        string `json:"kind"`
	Value       string `json:"value"`             // display value
	Source      string `json:"source"`            // "default" | "manual"
	Raw         string `json:"raw"`               // editable raw value (int/text kinds)
	State       string `json:"state,omitempty"`   // tri/nav kinds: "default" | "on" | "off"
	Default     string `json:"default,omitempty"` // effective value restored by "default"
	NextSession bool   `json:"next_session"`
	// Reasons: the facts behind a computed value (max_parallel_agents auto).
	Reasons []config.AutoReason `json:"reasons,omitempty"`
}

// knobDef is the static part of a knob row.
type knobDef struct {
	key         string
	desc        string
	kind        string
	nextSession bool
}

// knobDefs mirrors settingsRows() in the TUI — same keys, same order. The
// work-limit settings (config.LimitKnobs) follow the background-command
// monitor's thresholds.
func knobDefs() []knobDef {
	defs := baseKnobDefs()
	for i, d := range defs {
		if d.key != "bg_anomaly_min_runs" {
			continue
		}
		var limits []knobDef
		for _, k := range config.LimitKnobs() {
			limits = append(limits, knobDef{k.Key, k.Desc, knobInt, false})
		}
		return append(defs[:i+1], append(limits, defs[i+1:]...)...)
	}
	return defs
}

func baseKnobDefs() []knobDef {
	return []knobDef{
		{"queue_merge", "combine pending messages after each reply", "queue_merge", false},
		{"orchestrator", "default: delegate adaptively; on: always orchestrate substantial work; off: never spawn workers", knobTri, true},
		{"show_generation_speed", "show measured generation tokens per second after each reply", knobTri, false},
		{"update_notify", "check for a new release in the background once a day and show a notice; never downloads", knobTri, false},
		{"assistant_edit", "show Edit and Restore original on AI replies; Copy is always available", knobTri, false},
		{"assistant_edit_model_sees", "edited AI replies replace the original in what the model sees on the next run; editing an older message invalidates the provider prompt cache from that point, so the next reply is slower and more expensive once", knobTri, false},
		{"cost_currency", "cost display currency; historical NBP rates; accounting stays in USD", knobCurrency, false},
		{"allow_all", "allow absolute file/search paths outside the active workspace; sensitive system folders stay blocked", knobTri, false},
		{"discard_previous_reasoning", "omit completed replies' reasoning from the next turn; preserve the transcript and required tool-call blocks; default off", knobTri, false},
		{"thinking", "chain-of-thought for local soft-switch models (Qwen /no_think)", knobTri, false},
		{"navigator", "pre-request route (chat/advisor/coordinator) decision mode", knobNav, true},
		{"stable_toolset", "keep the tools list fixed all session (KV-cache friendly)", knobTri, true},
		{"cache_prompt", "ask local llama.cpp servers to reuse the KV prompt cache", knobTriAuto, true},
		{"darwin", "let the model start darwin best-of-N runs; off hides the tool (your /darwin command still works)", knobTri, true},
		{"darwin_parallel", "run darwin best-of-N agents concurrently vs one at a time", knobTriAuto, true},
		{"darwin_models", "darwin candidate models, round-robin; semicolon-separated \"model\" or \"provider/model\" (mix local + cloud; empty = active model)", knobText, true},
		{"darwin_judge_model", "model that judges darwin candidates (\"model\" or \"provider/model\"; empty = active model)", knobText, true},
		{"darwin_pool_size", "how many darwin candidates run (1-10); 0 = the model decides (usually 3)", knobInt, true},
		{"darwin_auto_merge", "let darwin merge the winner into the current branch by itself; off = you apply it manually", knobTri, true},
		{"task_parallel", "run multiple task delegations from one turn concurrently", knobTriAuto, true},
		{"context_policy", "context management policy (automatic)", knobReadonly, false},
		{"context_window", "context window override in tokens; 0 = detected model limit", knobInt, true},
		{"prune_protect_tokens", "recent tool-result tokens protected from pruning; 0 = default", knobInt, true},
		{"memory", "persistent memory: briefing and recall in the prompt, remember/recall tools and automatic saves; off keeps stored memory untouched", knobTri, false},
		{"memory_briefing_tokens", "hard token budget for the session-start memory briefing", knobInt, true},
		{"task_max_steps", "optional step budget of one worker run; empty = off (no step cap, loops are detected instead); reaching it pauses the worker, it can be continued", knobInt, true},
		{"task_max_minutes", "optional time budget of one worker run in minutes; empty = off; reaching it pauses the worker, it can be continued", knobInt, true},
		{"task_max_tokens", "optional token budget of a worker; empty = off; reaching it pauses the worker, a resume grants a new budget", knobInt, true},
		{"max_parallel_agents", "how many delegated workers may run at the same time; empty = auto (from free memory and what running commands use, held while commands saturate the CPU and after a provider's recent HTTP 429s), 0 or unlimited = no limit. A task above the limit waits for a free slot instead of being refused; a task the coordinator waits on starts at once. High values multiply cost and provider rate limits (HTTP 429); a local LM Studio server answers one request at a time", knobText, true},
		{"background_wake_delegate", "automatically assign next planned tasks when a worker slot frees up; never repeats a failed, interrupted or stopped worker and never resumes a stopped one; default on", knobTri, true},
		{"background_wake_max_auto", "automatic wake-ups for finished background agents in a row that made no progress (no new worker, file change, command or goal update) before reports wait for you; a turn with progress resets the count; 0 = default 20", knobInt, true},
		{"worker_idle_minutes", "stop a worker after this many minutes with no model reply, no finished tool call and no output or CPU from its commands; 0 = default 30", knobInt, false},
		{"worker_max_hours", "absolute cap of one worker run in hours (last safety net); 0 = default 24", knobInt, false},
		{"auto_resume_workers", "let automatic turns resume workers stopped by a usage limit, network error, watchdog, restart or transient provider error, in conversations where you granted it; never workers you stopped", knobTri, false},
		{"auto_resume_per_day", "automatic resumes per worker per day; 0 = default 3", knobInt, false},
		{"bench_slot_max_minutes", "safety backstop of one hold of the exclusive benchmark slot in minutes (it is released earlier when its holder goes idle, bench_slot_idle_minutes); 0 = default 240", knobInt, false},
		{"bg_command_max_hours", "safety ceiling of a command running in the background, in hours; its owner is warned before; 0 = default 4", knobInt, false},
		{"bg_hang_minutes", "background command without history: minutes with no output and almost no CPU before a factual alert to its worker (nothing is stopped); 0 = default 10", knobInt, false},
		{"bg_hang_min_minutes", "lowest silence threshold learned from a command's history, in minutes; 0 = default 2", knobInt, false},
		{"bg_busy_minutes", "background command without history: minutes of high CPU with no output before an alert (nothing is stopped); 0 = default 30", knobInt, false},
		{"bg_quiet_factor", "silence threshold of a command with history = this factor x the p90 of its longest silences; empty = default 3", knobText, false},
		{"bg_idle_cpu_percent", "below this CPU (% of one core) a background command's processes count as idle; empty = default 2", knobText, false},
		{"bg_busy_cpu_percent", "at or above this CPU (% of one core) they count as busy; empty = default 50", knobText, false},
		{"bg_anomaly_factor", "a command running longer than max(factor x median, p90) of its history is reported as unusually long; empty = default 2", knobText, false},
		{"bg_anomaly_min_runs", "complete past runs needed before a command's history is used; 0 = default 5", knobInt, false},
		{"max_parallel_agents_per_provider", "optional cap per provider, provider=number separated by ';' (e.g. lmstudio=1; openrouter=4); empty = none", knobText, true},
		{"task_model", "worker model/host for task delegation (\"model\" or \"provider/model\"; empty = coordinator's model)", knobText, true},
		{"task_reasoning_effort", "worker thinking level; empty = inherit main model", knobText, true},
		{"task_fast_mode", "Codex fast mode (priority tier) for workers; default = as the main chat's per-model setting", knobTri, true},
		{"advisor_reasoning_effort", "advisor thinking level; empty = inherit main model", knobText, true},
		{"advisor_fast_mode", "Codex fast mode for advisor second opinions; default = as the main chat's per-model setting", knobTri, true},
		{"review_reasoning_effort", "review thinking level; empty = inherit main model", knobText, true},
		{"review_fast_mode", "Codex fast mode for post-work review and draft verdicts; default = as the main chat's per-model setting", knobTri, true},
		{"darwin_reasoning_effort", "Darwin candidate and judge thinking level; empty = inherit main model", knobText, true},
		{"darwin_fast_mode", "Codex fast mode for Darwin candidates and judge; default = as the main chat's per-model setting", knobTri, true},
		{"consult_fast_mode", "Codex fast mode for consult samples and judge; default = as the main chat's per-model setting", knobTri, true},
		{"advisor_model", "model/host for task advise:true second opinions (\"model\" or \"provider/model\"; empty = worker model; off = no advisor)", knobText, true},
		{"review_model", "post-work review: after a file-changing turn this model checks the changes and sends notes back to the main model (\"model\" or \"provider/model\"; empty or off = no review)", knobText, true},
		{"orchestrator_model", "coordinator model/host (\"model\" or \"provider/model\"; empty = the main model coordinates; pair with task_model for a two-model setup)", knobText, true},
		{"compact_model", "optional model/host for context summaries (\"model\" or \"provider/model\"; empty = active model)", knobText, true},
		{"compact_fast_mode", "Codex fast mode for context compaction and summaries; default = as the main chat's per-model setting", knobTri, true},
		{"fallback_models", "ordered opt-in main-model failover list; semicolon-separated provider/model references", knobText, true},
		{"fallback_cooldown_seconds", "seconds to skip a backend that failed before first output", knobInt, true},
		{"max_retries", "retries after a temporary provider error (503, 429, overloaded, dropped connection); 0 = none, -1 or inf = until it works or you press Stop; default 5", knobText, false},
		{"retry_unknown_errors", "also retry provider errors that are not recognized; auth, invalid request, unknown model and context overflow are never retried", knobTri, false},
		{"requests_per_minute", "client-side limit of requests per minute to each provider endpoint, shared by all parallel workers; 0 = off", knobInt, false},
		{"auto_reset_credits", "redeem a banked ChatGPT rate-limit reset automatically when an account's limit is nearly used up", knobTri, false},
		{"auto_reset_threshold", "auto reset when less than this % of the limit remains (1-79, default 10)", knobInt, false},
		{"noop_gate", "skip a batch (-p) run with zero LLM calls when nothing changed since the last identical run", knobTri, false},
		{"preflight_repo", "append a compact repo-state block to the first message and worker briefings (git optional)", knobTri, true},
		{"draft_verify", "worker drafts file changes; objective sieve + big-model verdict gate them", knobTri, true},
		{"draft_verify_max_rounds", "cap on REVISE round-trips before the big model takes over", knobInt, true},
		{"verify_commands", "objective sieve for draft-verify — semicolon-separated (e.g. go build ./... ; go test ./...)", knobText, true},
		{"workdir_cleanup", "let the daily idle maintenance delete SuperCli's own old work folders (zip extracts, headless browser profiles, staging); never project files, never while a worker runs; default off", knobTri, false},
		{"workdir_max_age_days", "work folders untouched this many days are removed (automatic cleanup and Clean now); 0 = default 7", knobInt, false},
		{"default_model", "startup model — change from the model picker", knobReadonly, false},
		{"default_provider", "startup provider — change from the model picker or providers panel", knobReadonly, false},
	}
}

// knobValue computes a knob's display value, source and editable raw
// form from the loaded config, mirroring settingValueSource in the TUI.
func knobValue(c *config.TomlConfig, key string) (value, source, raw string) {
	switch key {
	case "queue_merge":
		if c.QueueMerge == "auto" {
			return "auto", "manual", "auto"
		}
		return "off", "default", "off"
	case "orchestrator":
		if c.Orchestrator == nil {
			return "auto", "default", ""
		}
		if *c.Orchestrator {
			return "on", "manual", ""
		}
		return "off", "manual", ""
	case "allow_all":
		if c.AllowAll {
			return "on", "manual", ""
		}
		return "off", "default", ""
	case "discard_previous_reasoning":
		v, source := triKnob(c.DiscardPreviousReasoning, "off")
		return v, source, ""
	case "show_generation_speed":
		v, source := triKnob(c.ShowGenerationSpeed, "on")
		return v, source, ""
	case "update_notify":
		v, source := triKnob(c.UpdateNotify, "on")
		return v, source, ""
	case "assistant_edit":
		v, source := triKnob(c.AssistantEdit, "off")
		return v, source, ""
	case "assistant_edit_model_sees":
		v, source := triKnob(c.AssistantEditModelSees, "off")
		return v, source, ""
	case "cost_currency":
		value := config.EffectiveCostCurrency(*c)
		if strings.TrimSpace(c.CostCurrency) == "" {
			return value, "default", value
		}
		return value, "manual", value
	case "thinking":
		v := "on"
		if !llm.ThinkingEnabled() {
			v = "off"
		}
		if c.Thinking == nil {
			return v, "default", ""
		}
		return v, "manual", ""
	case "navigator":
		if strings.TrimSpace(c.Navigator) == "" {
			return "auto", "default", ""
		}
		return c.Navigator, "manual", ""
	case "stable_toolset":
		v, s := triKnob(c.StableToolset, "on")
		return v, s, ""
	case "cache_prompt":
		v, s := triAutoKnob(c.CachePrompt, "on", "off")
		return v, s, ""
	case "darwin_parallel":
		v, s := triAutoKnob(c.DarwinParallel, "parallel", "sequential")
		return v, s, ""
	case "darwin_models":
		if len(c.DarwinModels) == 0 {
			return "default (active model)", "default", ""
		}
		joined := strings.Join(c.DarwinModels, " ; ")
		return joined, "manual", joined
	case "darwin_judge_model":
		if strings.TrimSpace(c.DarwinJudgeModel) == "" {
			return "default (active model)", "default", ""
		}
		return c.DarwinJudgeModel, "manual", c.DarwinJudgeModel
	case "darwin_pool_size":
		return intKnob(c.DarwinPoolSize, "auto")
	case "darwin_auto_merge":
		v, s := triKnob(c.DarwinAutoMerge, "off")
		return v, s, ""
	case "darwin":
		v, s := triKnob(c.Darwin, "off")
		return v, s, ""
	case "task_parallel":
		v, s := triAutoKnob(c.TaskParallel, "parallel", "sequential")
		return v, s, ""
	case "task_fast_mode", "advisor_fast_mode", "review_fast_mode", "darwin_fast_mode", "consult_fast_mode", "compact_fast_mode":
		v, s := triKnob(*config.FastModeRoleFields(c)[strings.TrimSuffix(key, "_fast_mode")], "default (main model)")
		return v, s, ""
	case "context_policy":
		return "auto", "default", ""
	case "context_window":
		return intKnob(c.ContextWindow, "auto")
	case "prune_protect_tokens":
		return intKnob(c.PruneProtectTokens, "40000")
	case "memory":
		v, s := triKnob(c.Memory.Enabled, "on")
		return v, s, ""
	case "memory_briefing_tokens":
		return intKnob(c.MemoryBriefingTokens, "700/300 by tier")
	case "task_max_steps":
		return intKnob(c.TaskMaxSteps, "off")
	case "task_max_minutes":
		return intKnob(c.TaskMaxMinutes, "off")
	case "task_max_tokens":
		return intKnob(int(c.TaskMaxTokens), "no cap")
	case "max_parallel_agents":
		if c.MaxParallelAgents == nil || *c.MaxParallelAgents < 0 {
			return "auto (" + strconv.Itoa(agent.AutoParallelLimit().Limit) + ")", "default", ""
		}
		if *c.MaxParallelAgents == 0 {
			return "unlimited", "manual", "0"
		}
		return strconv.Itoa(*c.MaxParallelAgents), "manual", strconv.Itoa(*c.MaxParallelAgents)
	case "background_wake_max_auto":
		return intKnob(c.BackgroundWakeMaxAuto, strconv.Itoa(agent.DefaultWakeMaxConsecutive))
	case "worker_idle_minutes":
		return intKnob(c.WorkerIdleMinutes, strconv.Itoa(int(agent.DefaultWorkerIdleLimit/time.Minute)))
	case "worker_max_hours":
		return intKnob(c.WorkerMaxHours, strconv.Itoa(int(agent.DefaultWorkerAbsoluteLimit/time.Hour)))
	case "auto_resume_workers":
		v, s := triKnob(c.AutoResumeWorkers, "off")
		return v, s, ""
	case "auto_resume_per_day":
		return intKnob(c.AutoResumePerDay, strconv.Itoa(agent.DefaultAutoResumePerDay))
	case "bench_slot_max_minutes":
		return intKnob(c.BenchSlotMaxMinutes, strconv.Itoa(int(agent.DefaultBenchSlotMaxHold/time.Minute)))
	case "bg_command_max_hours", "bg_hang_minutes", "bg_hang_min_minutes", "bg_busy_minutes", "bg_anomaly_min_runs",
		"bg_quiet_factor", "bg_idle_cpu_percent", "bg_busy_cpu_percent", "bg_anomaly_factor":
		return bgKnob(c, key)
	case "max_parallel_agents_per_provider":
		if len(c.MaxParallelAgentsPerProvider) == 0 {
			return "default (none)", "default", ""
		}
		v := config.FormatProviderAgentLimits(c.MaxParallelAgentsPerProvider)
		return v, "manual", v
	case "task_model":
		if strings.TrimSpace(c.TaskModel) == "" {
			return "default (coordinator's model)", "default", ""
		}
		return c.TaskModel, "manual", c.TaskModel
	case "task_reasoning_effort", "advisor_reasoning_effort", "review_reasoning_effort", "darwin_reasoning_effort":
		effort := map[string]string{
			"task_reasoning_effort":    c.TaskReasoningEffort,
			"advisor_reasoning_effort": c.AdvisorReasoningEffort,
			"review_reasoning_effort":  c.ReviewReasoningEffort,
			"darwin_reasoning_effort":  c.DarwinReasoningEffort,
		}[key]
		if strings.TrimSpace(effort) == "" {
			return "default (main model's effort)", "default", ""
		}
		return effort, "manual", effort
	case "advisor_model":
		if strings.TrimSpace(c.AdvisorModel) == "" {
			return "default (worker model)", "default", ""
		}
		return c.AdvisorModel, "manual", c.AdvisorModel
	case "review_model":
		if strings.TrimSpace(c.ReviewModel) == "" {
			return "off", "default", ""
		}
		if config.ReviewDisabled(*c) {
			return "off", "manual", c.ReviewModel
		}
		return c.ReviewModel, "manual", c.ReviewModel
	case "orchestrator_model":
		if strings.TrimSpace(c.OrchestratorModel) == "" {
			return "default (main model)", "default", ""
		}
		return c.OrchestratorModel, "manual", c.OrchestratorModel
	case "compact_model":
		if strings.TrimSpace(c.CompactModel) == "" {
			return "default (active model)", "default", ""
		}
		return c.CompactModel, "manual", c.CompactModel
	case "fallback_models":
		if len(c.FallbackModels) == 0 {
			return "off (no automatic paid fallback)", "default", ""
		}
		joined := strings.Join(c.FallbackModels, " ; ")
		return joined, "manual", joined
	case "fallback_cooldown_seconds":
		return intKnob(c.FallbackCooldownSeconds, "30")
	case "max_retries":
		n := c.MaxRetriesSetting()
		label := strconv.Itoa(n)
		if n < 0 {
			label = "∞"
		}
		if c.MaxRetries == nil {
			return "default (" + label + ")", "default", ""
		}
		return label, "manual", strconv.Itoa(n)
	case "retry_unknown_errors":
		v, s := triKnob(c.RetryUnknownErrors, "off")
		return v, s, ""
	case "requests_per_minute":
		return intKnob(c.RequestsPerMinute, "off")
	case "auto_reset_credits":
		v, s := triKnob(c.AutoResetCredits, "off")
		return v, s, ""
	case "auto_reset_threshold":
		return intKnob(c.AutoResetThreshold, "10")
	case "noop_gate":
		v, s := triKnob(c.NoopGate, "off")
		return v, s, ""
	case "preflight_repo":
		v, s := triKnob(c.PreflightRepo, "on")
		return v, s, ""
	case "draft_verify":
		v, s := triKnob(c.DraftVerify, "off")
		return v, s, ""
	case "background_wake_delegate":
		v, s := triKnob(c.BackgroundWakeDelegate, "on")
		return v, s, ""
	case "draft_verify_max_rounds":
		return intKnob(c.DraftVerifyMaxRounds, "2")
	case "verify_commands":
		if len(c.VerifyCommands) == 0 {
			return "none (diff-only verdict)", "default", ""
		}
		joined := strings.Join(c.VerifyCommands, " ; ")
		return joined, "manual", joined
	case "workdir_cleanup":
		v, s := triKnob(c.Housekeeping.WorkdirCleanup, "off")
		return v, s, ""
	case "workdir_max_age_days":
		return intKnob(c.Housekeeping.WorkdirMaxAgeDays, strconv.Itoa(config.DefaultWorkdirMaxAgeDays))
	case "default_model":
		return dashKnob(c.DefaultModel), "set via model picker", ""
	case "default_provider":
		return dashKnob(c.DefaultProvider), "set via providers", ""
	}
	if k, ok := config.LimitKnobByKey(key); ok {
		return intKnob(*k.Ptr(c), strconv.Itoa(k.Default))
	}
	return "", "", ""
}

func triKnob(p *bool, def string) (value, source string) {
	if p == nil {
		return def, "default"
	}
	if *p {
		return "on", "manual"
	}
	return "off", "manual"
}

func triAutoKnob(p *bool, on, off string) (value, source string) {
	if p == nil {
		return "auto", "default"
	}
	if *p {
		return on, "manual"
	}
	return off, "manual"
}

func intKnob(v int, def string) (value, source, raw string) {
	if v == 0 {
		return "default (" + def + ")", "default", ""
	}
	return strconv.Itoa(v), "manual", strconv.Itoa(v)
}

// knobState returns the raw switch position for tri/nav kinds so the
// front-end's segmented control does not have to reverse-map display
// labels like "parallel"/"sequential" back onto on/off.
func knobState(c *config.TomlConfig, key string) string {
	tri := func(p *bool) string {
		if p == nil {
			return "default"
		}
		if *p {
			return "on"
		}
		return "off"
	}
	switch key {
	case "orchestrator":
		return tri(c.Orchestrator)
	case "allow_all":
		// Unset reads as the default (off), like every other switch.
		if c.AllowAll {
			return "on"
		}
		return "default"
	case "discard_previous_reasoning":
		return tri(c.DiscardPreviousReasoning)
	case "show_generation_speed":
		return tri(c.ShowGenerationSpeed)
	case "update_notify":
		return tri(c.UpdateNotify)
	case "memory":
		return tri(c.Memory.Enabled)
	case "assistant_edit":
		return tri(c.AssistantEdit)
	case "assistant_edit_model_sees":
		return tri(c.AssistantEditModelSees)
	case "thinking":
		return tri(c.Thinking)
	case "navigator":
		if strings.TrimSpace(c.Navigator) == "" {
			return "default"
		}
		return c.Navigator
	case "stable_toolset":
		return tri(c.StableToolset)
	case "cache_prompt":
		return tri(c.CachePrompt)
	case "darwin_parallel":
		return tri(c.DarwinParallel)
	case "darwin_auto_merge":
		return tri(c.DarwinAutoMerge)
	case "darwin":
		return tri(c.Darwin)
	case "task_parallel":
		return tri(c.TaskParallel)
	case "task_fast_mode", "advisor_fast_mode", "review_fast_mode", "darwin_fast_mode", "consult_fast_mode", "compact_fast_mode":
		return tri(*config.FastModeRoleFields(c)[strings.TrimSuffix(key, "_fast_mode")])
	case "noop_gate":
		return tri(c.NoopGate)
	case "retry_unknown_errors":
		return tri(c.RetryUnknownErrors)
	case "auto_reset_credits":
		return tri(c.AutoResetCredits)
	case "auto_resume_workers":
		return tri(c.AutoResumeWorkers)
	case "preflight_repo":
		return tri(c.PreflightRepo)
	case "draft_verify":
		return tri(c.DraftVerify)
	case "background_wake_delegate":
		return tri(c.BackgroundWakeDelegate)
	case "workdir_cleanup":
		return tri(c.Housekeeping.WorkdirCleanup)
	}
	return ""
}

// knobDefault makes the reset target explicit in the UI. Fixed tri-state
// defaults must never require reading code to learn whether "default" means
// on or off; backend-aware policies deliberately report auto.
func knobDefault(key string) string {
	switch key {
	case "cost_currency":
		return "USD"
	case "orchestrator", "navigator", "cache_prompt", "darwin_parallel", "task_parallel":
		return "auto"
	case "thinking", "stable_toolset", "preflight_repo", "show_generation_speed", "update_notify", "memory", "background_wake_delegate":
		return "on"
	case "allow_all", "noop_gate", "draft_verify", "discard_previous_reasoning", "darwin", "darwin_auto_merge", "assistant_edit", "assistant_edit_model_sees", "retry_unknown_errors", "requests_per_minute", "auto_reset_credits", "auto_resume_workers", "workdir_cleanup":
		return "off"
	case "auto_reset_threshold":
		return "10"
	case "max_retries":
		return "5"
	case "max_parallel_agents":
		return "auto"
	case "background_wake_max_auto":
		return strconv.Itoa(agent.DefaultWakeMaxConsecutive)
	case "worker_idle_minutes":
		return strconv.Itoa(int(agent.DefaultWorkerIdleLimit / time.Minute))
	case "worker_max_hours":
		return strconv.Itoa(int(agent.DefaultWorkerAbsoluteLimit / time.Hour))
	case "auto_resume_per_day":
		return strconv.Itoa(agent.DefaultAutoResumePerDay)
	case "bench_slot_max_minutes":
		return strconv.Itoa(int(agent.DefaultBenchSlotMaxHold / time.Minute))
	case "bg_command_max_hours", "bg_hang_minutes", "bg_hang_min_minutes", "bg_busy_minutes", "bg_anomaly_min_runs",
		"bg_quiet_factor", "bg_idle_cpu_percent", "bg_busy_cpu_percent", "bg_anomaly_factor":
		_, _, def := bgKnobFields(&config.TomlConfig{}, key)
		return def
	case "workdir_max_age_days":
		return strconv.Itoa(config.DefaultWorkdirMaxAgeDays)
	default:
		if k, ok := config.LimitKnobByKey(key); ok {
			return strconv.Itoa(k.Default)
		}
		return ""
	}
}

func dashKnob(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// knobSet applies one wire value to the config. Tri-state knobs accept
// "on"/"off"/"default" (and "auto" as an alias for default); the
// navigator accepts "auto"/"on"/"off"; int knobs a non-negative number
// or "" (default); text knobs any string ("" = default). Live side
// effects match the TUI (thinking, cache_prompt).
