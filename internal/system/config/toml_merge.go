// Package config loads SuperCli's runtime configuration from
// TOML files, environment variables, and command-line flags.
//
// Hierarchy (highest priority wins):
//
//	CLI flags > env vars > project config > global config
//
// Global config:  <data dir>/config.toml (portable: supercli-data next to the binary)
// Project config: <cwd>/.supercli/config.toml
// CLI override:   --config <path>
package config

func mergeToml(dst *TomlConfig, src TomlConfig) {
	mergeHousekeeping(&dst.Housekeeping, src.Housekeeping)
	mergeMediaGeneration(&dst.MediaGeneration, src.MediaGeneration)
	if src.DefaultModel != "" {
		dst.DefaultModel = src.DefaultModel
	}
	if src.DefaultProvider != "" {
		dst.DefaultProvider = src.DefaultProvider
	}
	if src.DraftMode != "" {
		dst.DraftMode = src.DraftMode
	}
	if src.DraftModel != "" {
		dst.DraftModel = src.DraftModel
	}
	if src.MaxCreditsPerSession != 0 {
		dst.MaxCreditsPerSession = src.MaxCreditsPerSession
	}
	if src.MaxCreditsPerDay != 0 {
		dst.MaxCreditsPerDay = src.MaxCreditsPerDay
	}
	if src.Provider != "" {
		dst.Provider = src.Provider
	}
	if src.Debug {
		dst.Debug = true
	}
	// NoColor: only override if explicitly set to true
	// (we can't distinguish "not set" from "false" with
	// bool in TOML, so we use a pointer approach in the
	// raw decode — but for simplicity, we merge all bools).
	// In practice: project config can set no_color = true.
	if src.ShowGenerationSpeed != nil {
		dst.ShowGenerationSpeed = src.ShowGenerationSpeed
	}
	if src.CostCurrency != "" {
		dst.CostCurrency = src.CostCurrency
	}
	if src.NoColor {
		dst.NoColor = true
	}
	if src.CodexFastModels != nil {
		dst.CodexFastModels = append([]string(nil), src.CodexFastModels...)
	}
	if src.ReasoningEffort != "" {
		dst.ReasoningEffort = src.ReasoningEffort
	}
	if src.MaxSteps > 0 {
		dst.MaxSteps = src.MaxSteps
	}
	if src.ReflectEvery != 0 {
		dst.ReflectEvery = src.ReflectEvery
	}
	// Model tier rules: project overrides global entirely
	// (same semantics as Providers).
	if len(src.ModelTiers) > 0 {
		dst.ModelTiers = src.ModelTiers
	}
	if src.SmallFullTools {
		dst.SmallFullTools = true
	}
	if src.StableToolset != nil {
		dst.StableToolset = src.StableToolset
	}
	if src.ContextTailPinning != nil {
		dst.ContextTailPinning = src.ContextTailPinning
	}
	if src.TaskMaxSteps != 0 {
		dst.TaskMaxSteps = src.TaskMaxSteps
	}
	if src.MaxParallelAgents != nil {
		v := *src.MaxParallelAgents
		dst.MaxParallelAgents = &v
	}
	if len(src.MaxParallelAgentsPerProvider) > 0 {
		dst.MaxParallelAgentsPerProvider = make(map[string]int, len(src.MaxParallelAgentsPerProvider))
		for k, v := range src.MaxParallelAgentsPerProvider {
			dst.MaxParallelAgentsPerProvider[k] = v
		}
	}
	if src.TaskMaxTokens != 0 {
		dst.TaskMaxTokens = src.TaskMaxTokens
	}
	if src.TaskModel != "" {
		dst.TaskModel = src.TaskModel
	}
	if src.QueueMerge != "" {
		dst.QueueMerge = src.QueueMerge
	}
	if src.TaskReasoningEffort != "" {
		dst.TaskReasoningEffort = src.TaskReasoningEffort
	}
	for _, f := range []struct {
		dst **bool
		src *bool
	}{
		{&dst.TaskFastMode, src.TaskFastMode}, {&dst.AdvisorFastMode, src.AdvisorFastMode},
		{&dst.ReviewFastMode, src.ReviewFastMode}, {&dst.DarwinFastMode, src.DarwinFastMode},
		{&dst.ConsultFastMode, src.ConsultFastMode}, {&dst.CompactFastMode, src.CompactFastMode},
	} {
		if f.src != nil {
			*f.dst = f.src
		}
	}
	if src.AdvisorReasoningEffort != "" {
		dst.AdvisorReasoningEffort = src.AdvisorReasoningEffort
	}
	if src.ReviewReasoningEffort != "" {
		dst.ReviewReasoningEffort = src.ReviewReasoningEffort
	}
	if src.DarwinReasoningEffort != "" {
		dst.DarwinReasoningEffort = src.DarwinReasoningEffort
	}
	if src.AdvisorModel != "" {
		dst.AdvisorModel = src.AdvisorModel
	}
	if src.ReviewModel != "" {
		dst.ReviewModel = src.ReviewModel
	}
	if src.ReviewMaxRounds != 0 {
		dst.ReviewMaxRounds = src.ReviewMaxRounds
	}
	if src.ReviewTakeover != nil {
		dst.ReviewTakeover = src.ReviewTakeover
	}
	if src.ReviewHandoffAfter != "" {
		dst.ReviewHandoffAfter = src.ReviewHandoffAfter
	}
	if src.CompactModel != "" {
		dst.CompactModel = src.CompactModel
	}
	if src.DraftVerify != nil {
		dst.DraftVerify = src.DraftVerify
	}
	if len(src.VerifyCommands) > 0 {
		dst.VerifyCommands = src.VerifyCommands
	}
	if src.DraftVerifyMaxRounds != 0 {
		dst.DraftVerifyMaxRounds = src.DraftVerifyMaxRounds
	}
	if src.DiscardPreviousReasoning != nil {
		dst.DiscardPreviousReasoning = src.DiscardPreviousReasoning
	}
	if src.Thinking != nil {
		dst.Thinking = src.Thinking
	}
	if src.Navigator != "" {
		dst.Navigator = src.Navigator
	}
	if src.Orchestrator != nil {
		dst.Orchestrator = src.Orchestrator
	}
	if src.DarwinParallel != nil {
		dst.DarwinParallel = src.DarwinParallel
	}
	if len(src.DarwinModels) > 0 {
		dst.DarwinModels = src.DarwinModels
	}
	if src.DarwinJudgeModel != "" {
		dst.DarwinJudgeModel = src.DarwinJudgeModel
	}
	if src.DarwinPoolSize > 0 {
		dst.DarwinPoolSize = src.DarwinPoolSize
	}
	if src.DarwinAutoMerge != nil {
		dst.DarwinAutoMerge = src.DarwinAutoMerge
	}
	if src.Darwin != nil {
		dst.Darwin = src.Darwin
	}
	if src.TaskParallel != nil {
		dst.TaskParallel = src.TaskParallel
	}
	if src.BackgroundWake != "" {
		dst.BackgroundWake = src.BackgroundWake
	}
	if src.BackgroundWakeDebounceMS != 0 {
		dst.BackgroundWakeDebounceMS = src.BackgroundWakeDebounceMS
	}
	if src.CommandTimeoutMS != 0 {
		dst.CommandTimeoutMS = src.CommandTimeoutMS
	}
	if src.BackgroundWakeDelegate != nil {
		dst.BackgroundWakeDelegate = src.BackgroundWakeDelegate
	}
	if src.BackgroundWakeMaxAuto != 0 {
		dst.BackgroundWakeMaxAuto = src.BackgroundWakeMaxAuto
	}
	if len(src.CheckpointExclude) > 0 {
		dst.CheckpointExclude = append([]string(nil), src.CheckpointExclude...)
	}
	if src.CachePrompt != nil {
		dst.CachePrompt = src.CachePrompt
	}
	mergeSampling(&dst.Sampling, src.Sampling)
	if src.SlotCache != nil {
		dst.SlotCache = src.SlotCache
	}
	if src.NoopGate != nil {
		dst.NoopGate = src.NoopGate
	}
	if src.PreflightRepo != nil {
		dst.PreflightRepo = src.PreflightRepo
	}
	if src.UpdateNotify != nil {
		dst.UpdateNotify = src.UpdateNotify
	}
	if src.AssistantEdit != nil {
		dst.AssistantEdit = src.AssistantEdit
	}
	if src.AssistantEditModelSees != nil {
		dst.AssistantEditModelSees = src.AssistantEditModelSees
	}
	if src.ContextWindow > 0 {
		dst.ContextWindow = src.ContextWindow
	}
	if src.PruneProtectTokens != 0 {
		dst.PruneProtectTokens = src.PruneProtectTokens
	}
	if src.CompletionCheck != nil {
		dst.CompletionCheck = src.CompletionCheck
	}
	if src.NameCheck != nil {
		dst.NameCheck = src.NameCheck
	}
	if src.ComputeHint != nil {
		dst.ComputeHint = src.ComputeHint
	}
	if src.MemoryBriefingTokens > 0 {
		dst.MemoryBriefingTokens = src.MemoryBriefingTokens
	}
	if src.Memory.Enabled != nil {
		dst.Memory.Enabled = src.Memory.Enabled
	}
	// Providers list: project overrides global entirely.
	if len(src.Providers) > 0 {
		dst.Providers = src.Providers
	}
	if len(src.FallbackModels) > 0 {
		dst.FallbackModels = src.FallbackModels
	}
	if src.FallbackCooldownSeconds > 0 {
		dst.FallbackCooldownSeconds = src.FallbackCooldownSeconds
	}
	if src.MaxRetries != nil {
		dst.MaxRetries = src.MaxRetries
	}
	if src.RetryUnknownErrors != nil {
		dst.RetryUnknownErrors = src.RetryUnknownErrors
	}
	if src.RequestsPerMinute > 0 {
		dst.RequestsPerMinute = src.RequestsPerMinute
	}
	// Model prices: append (user may add more).
	if len(src.ModelPrices) > 0 {
		dst.ModelPrices = src.ModelPrices
	}
	// Codex auth: field-wise override.
	if src.CodexAuth.ClientID != "" {
		dst.CodexAuth.ClientID = src.CodexAuth.ClientID
	}
	if src.CodexAuth.Issuer != "" {
		dst.CodexAuth.Issuer = src.CodexAuth.Issuer
	}
	if src.CodexAuth.BackendURL != "" {
		dst.CodexAuth.BackendURL = src.CodexAuth.BackendURL
	}
	// Council roster: project overrides global entirely
	// (same semantics as Providers).
	if len(src.Council.Models) > 0 {
		dst.Council.Models = src.Council.Models
	}
	// Web search: field-wise override.
	if src.WebSearch.Engine != "" {
		dst.WebSearch.Engine = src.WebSearch.Engine
	}
	if src.WebSearch.APIKey != "" {
		dst.WebSearch.APIKey = src.WebSearch.APIKey
	}
	if src.WebSearch.BaseURL != "" {
		dst.WebSearch.BaseURL = src.WebSearch.BaseURL
	}
	if src.WebSearch.Hosted != "" {
		dst.WebSearch.Hosted = src.WebSearch.Hosted
	}
	if src.WebSearch.HostedModel != "" {
		dst.WebSearch.HostedModel = src.WebSearch.HostedModel
	}
	if src.WebSearch.HostedAPIKey != "" {
		dst.WebSearch.HostedAPIKey = src.WebSearch.HostedAPIKey
	}
	if src.WebSearch.HostedBaseURL != "" {
		dst.WebSearch.HostedBaseURL = src.WebSearch.HostedBaseURL
	}
	if src.Mcp.ImageMode != "" {
		dst.Mcp.ImageMode = src.Mcp.ImageMode
	}
	// MCP servers: merged per name; a project entry overrides
	// the global entry with the same name.
	if len(src.Mcp.Servers) > 0 {
		if dst.Mcp.Servers == nil {
			dst.Mcp.Servers = make(map[string]McpServerConf, len(src.Mcp.Servers))
		}
		for name, s := range src.Mcp.Servers {
			dst.Mcp.Servers[name] = s
		}
	}
}

// MaxStepsOr returns the configured max_steps when positive, otherwise def —
// the caller's internal crash-safety backstop (agent.DefaultMaxSteps on
// every surface). This keeps the documented `max_steps` knob honoured while an
// empty config gets the shared default.
// CompletionCheckOr returns completion_check when set, otherwise def.
func (t TomlConfig) CompletionCheckOr(def bool) bool {
	if t.CompletionCheck != nil {
		return *t.CompletionCheck
	}
	return def
}

// ComputeHintOr returns compute_hint when set, otherwise def.
func (t TomlConfig) ComputeHintOr(def bool) bool {
	if t.ComputeHint != nil {
		return *t.ComputeHint
	}
	return def
}

// NameCheckOr returns name_check when set, otherwise def.
func (t TomlConfig) NameCheckOr(def bool) bool {
	if t.NameCheck != nil {
		return *t.NameCheck
	}
	return def
}

func (t TomlConfig) MaxStepsOr(def int) int {
	if t.MaxSteps > 0 {
		return t.MaxSteps
	}
	return def
}

// ResolveConfig builds the final config by merging layers.
// Hierarchy: global TOML < project TOML < env vars < flags.
// Returns the merged TomlConfig.
