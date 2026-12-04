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

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"supercli/internal/system/atomicfile"

	"github.com/BurntSushi/toml"
)

// TomlConfig is the on-disk TOML structure. All fields are
// optional — missing fields inherit from the next lower layer.
type TomlConfig struct {
	// Housekeeping is portable-data maintenance, independent of model settings.
	Housekeeping HousekeepingConfig `toml:"housekeeping"`

	// DefaultModel is the model id (e.g. "gpt-4o").
	DefaultModel string `toml:"default_model"`

	// DefaultProvider is the name of the provider to use
	// (matches a [[providers]].name entry). When set,
	// the provider's type, base_url, and api_key are
	// used on startup. This is the persistent equivalent
	// of selecting a provider+model in the TUI.
	DefaultProvider string `toml:"default_provider"`

	// Draft settings (F11).
	DraftMode  string `toml:"draft_mode"`
	DraftModel string `toml:"draft_model"`

	// Credit budgets (F7).
	MaxCreditsPerSession int64 `toml:"max_credits_per_session"`
	MaxCreditsPerDay     int64 `toml:"max_credits_per_day"`

	// UI.
	NoColor  bool   `toml:"no_color"`
	Language string `toml:"language"`
	// CostCurrency affects cost presentation; accounting remains in USD.
	CostCurrency string `toml:"cost_currency,omitempty"`
	// ShowGenerationSpeed displays measured output tokens/second; nil means on.
	ShowGenerationSpeed *bool `toml:"show_generation_speed"`
	// UpdateNotify shows a notice when a new release exists (background check
	// at most once a day, never downloads); nil means on.
	UpdateNotify *bool `toml:"update_notify"`
	// AssistantEdit shows Edit/Restore on AI replies in the GUI; nil means off.
	AssistantEdit *bool `toml:"assistant_edit"`
	// AssistantEditModelSees makes an edited reply replace the original in the
	// model context (next run); nil means off = display-only edits.
	AssistantEditModelSees *bool `toml:"assistant_edit_model_sees"`
	// OpenAIReasoningResponses routes official OpenAI reasoning models
	// (gpt-5*, o1/o3/o4*, codex*) of an "openai" provider on api.openai.com
	// to the Responses API, the only OpenAI API that honours the selected
	// reasoning level together with function tools; nil means on.
	OpenAIReasoningResponses *bool `toml:"openai_reasoning_responses"`

	// Provider configuration.
	Provider  string         `toml:"provider"`
	Providers []ProviderConf `toml:"providers"`

	// FallbackModels is an explicit, ordered main-model failover chain.
	// Entries use "providerName/model-id" to switch host/key, or a bare
	// model id to stay on the primary transport. Empty (the default) means
	// no cross-model failover and therefore can never trigger a paid model.
	FallbackModels []string `toml:"fallback_models"`
	// FallbackCooldownSeconds is how long a backend that failed before its
	// first output is skipped. Zero selects the conservative 30s default.
	FallbackCooldownSeconds int `toml:"fallback_cooldown_seconds"`

	// MaxRetries is how many times a request that failed with a temporary
	// provider error (HTTP 429/5xx/529, overloaded, in-stream rate limit,
	// dropped connection, network outage) is retried before the error is
	// shown. Accepted forms: a non-negative integer (0 = never retry), -1
	// (canonical) or the string "inf"/"infinite" = retry until it works or
	// the user stops the run. Unset = 5. Anything else falls back to 5 with
	// a logged warning. Read it through MaxRetriesSetting; it is `any`
	// because TOML has no integer-or-string type.
	MaxRetries any `toml:"max_retries,omitempty"`
	// RetryUnknownErrors also retries provider errors that are neither known
	// transient nor known permanent ("ignore errors"); auth, invalid request,
	// model-not-found and context overflow are still never retried. nil/false
	// = off.
	RetryUnknownErrors *bool `toml:"retry_unknown_errors,omitempty"`
	// RequestsPerMinute is the client-side request limit applied to every
	// provider endpoint without its own [[providers]].requests_per_minute.
	// 0 (default) = off.
	RequestsPerMinute int `toml:"requests_per_minute,omitzero"`
	// AutoResetCredits redeems a banked ChatGPT rate-limit reset by itself
	// when an account's limit is nearly used (below AutoResetThreshold %
	// remaining, 1-79, default 10) or a usage-limit error arrives. nil/false
	// = off: resets are then used only with the panel button.
	AutoResetCredits   *bool `toml:"auto_reset_credits,omitempty"`
	AutoResetThreshold int   `toml:"auto_reset_threshold,omitzero"`
	// WorkerIdleMinutes: a worker run with no model reply, no finished tool
	// call and no output or CPU from its commands for this long is stopped
	// (0 = 30). WorkerMaxHours: absolute cap of one worker run (0 = 24).
	WorkerIdleMinutes int `toml:"worker_idle_minutes,omitzero"`
	WorkerMaxHours    int `toml:"worker_max_hours,omitzero"`
	// AutoResumeWorkers allows automatic turns to resume workers stopped by
	// a limit, network, watchdog, restart or transient provider error, in
	// conversations the user granted it (nil/false = off).
	// AutoResumePerDay caps automatic resumes per worker per day (0 = 3).
	AutoResumeWorkers *bool `toml:"auto_resume_workers,omitempty"`
	AutoResumePerDay  int   `toml:"auto_resume_per_day,omitzero"`
	// BenchSlotMaxMinutes: hard maximum hold of a conversation's exclusive
	// benchmark slot: a safety backstop, the idle release ends it sooner (0 = 240).
	BenchSlotMaxMinutes int `toml:"bench_slot_max_minutes,omitzero"`
	// Background commands (internal/system/bgcmd): a command past its
	// foreground wait keeps running in the background. Its watchdog only
	// reports facts to the model; code stops it only at the safety ceiling.
	// Zero = built-in default (see bgcmd.DefaultConfig).
	BgCommandMaxHours int     `toml:"bg_command_max_hours,omitzero"`
	BgHangMinutes     int     `toml:"bg_hang_minutes,omitzero"`
	BgHangMinMinutes  int     `toml:"bg_hang_min_minutes,omitzero"`
	BgBusyMinutes     int     `toml:"bg_busy_minutes,omitzero"`
	BgQuietFactor     float64 `toml:"bg_quiet_factor,omitzero"`
	BgIdleCPUPercent  float64 `toml:"bg_idle_cpu_percent,omitzero"`
	BgBusyCPUPercent  float64 `toml:"bg_busy_cpu_percent,omitzero"`
	BgAnomalyFactor   float64 `toml:"bg_anomaly_factor,omitzero"`
	BgAnomalyMinRuns  int     `toml:"bg_anomaly_min_runs,omitzero"`
	// Work limits that used to be fixed numbers (limits.go). 0 = default.
	LoopEscalationResumes  int `toml:"loop_escalation_resumes,omitzero"`
	LoopWindowSteps        int `toml:"loop_window_steps,omitzero"`
	LoopWindowDistinct     int `toml:"loop_window_distinct,omitzero"`
	LoopErrorSharePercent  int `toml:"loop_error_share_percent,omitzero"`
	AutoStopPerDay         int `toml:"auto_stop_per_day,omitzero"`
	AutoResumeFailedPerDay int `toml:"auto_resume_failed_per_day,omitzero"`
	BenchSlotWaitMinutes   int `toml:"bench_slot_wait_minutes,omitzero"`
	BenchSlotIdleMinutes   int `toml:"bench_slot_idle_minutes,omitzero"`
	FastModeRetryMinutes   int `toml:"fast_mode_retry_minutes,omitzero"`
	DarwinMaxSteps         int `toml:"darwin_max_steps,omitzero"`
	DarwinMaxMinutes       int `toml:"darwin_max_minutes,omitzero"`
	// NetworkWaitMinutes: how long a model call waits for a lost network
	// connection to return before a resumable network stop. 0 = 10 minutes.
	NetworkWaitMinutes int `toml:"network_wait_minutes,omitzero"`

	// Sampling is the `[sampling]` table: temperature, top_p and friends.
	// Every field is optional; unset parameters are never sent, so the
	// model server keeps applying its own defaults. See SamplingConf.
	Sampling SamplingConf `toml:"sampling"`

	// Model price overrides (F28 source="user").
	ModelPrices []ModelPriceConf `toml:"model_prices"`

	// HiddenModels stores provider-scoped visibility references. Older bare
	// model IDs are migrated by providers.Manager on load.
	HiddenModels []string `toml:"hidden_models"`

	// ReasoningEffort is the default reasoning-effort level for
	// OpenAI-family reasoning models (none|minimal|low|medium|
	// high|xhigh|max). Empty = provider default. Set via /reasoning.
	ReasoningEffort string `toml:"reasoning_effort"`

	// CodexFastModels lists the Codex (ChatGPT backend) models with fast
	// mode on: requests carry service_tier "priority" (faster, uses the
	// plan's usage limits faster). Only models whose catalog advertises the
	// priority tier send it. Empty = off for every model.
	CodexFastModels []string `toml:"codex_fast_models,omitempty"`

	// Thinking toggles chain-of-thought for LOCAL models that honour
	// an in-prompt soft switch (Qwen /no_think). Tri-state: nil =
	// built-in default (thinking ON), explicit true/false overrides.
	// Set at runtime via /think on|off. Orthogonal to reasoning_effort
	// (which steers cloud reasoning models).
	Thinking *bool `toml:"thinking"`

	// DiscardPreviousReasoning omits native reasoning from completed replies.
	// nil/false keeps it; true omits it from future requests, never the archive.
	DiscardPreviousReasoning *bool `toml:"discard_previous_reasoning"`

	// Agent.
	MaxSteps int `toml:"max_steps"`
	// MaxStepsOr (below) is how consumers read it: 0 = no step budget, only
	// the internal crash-safety backstop (agent.DefaultMaxSteps).

	// ReflectEvery controls F5.a mid-run reflection. 0 selects the
	// adaptive signal-driven policy, a positive value forces a fixed
	// N-step interval, and a negative value disables reflection.
	ReflectEvery int `toml:"reflect_every"`

	// ModelTiers are user overrides for the model tier
	// cascade (internal/tier): case-insensitive glob on the
	// model name; first match wins. None ship by default.
	ModelTiers []ModelTierConf `toml:"model_tiers"`

	// SmallFullTools is the full-schema escape hatch for automatic tool
	// thinning. Despite the historical name, it also disables local-host
	// thinning for a large model on a private backend.
	SmallFullTools bool `toml:"small_full_tools"`

	// Orchestrator is the three-state delegation policy. Nil is adaptive:
	// the normal coordinator has full tools and delegates when useful.
	// True is hard orchestration: the main loop gets delegation plus a
	// read-only lookup set and must delegate substantial work. False is
	// never: worker tools are absent from the main agent entirely.
	// Set via /orchestrator auto|on|off; takes effect on the next launch,
	// because
	// swapping the tool list mid-session would break the KV-cache prefix.
	Orchestrator *bool `toml:"orchestrator"`

	// OrchestratorModel optionally routes the COORDINATOR (the main loop
	// that delegates work) to a separate model or provider, mirroring
	// task_model which routes the workers. Format: "model" or
	// "provider/model" (OpenRouter-style slashes stay part of the bare
	// model id unless the prefix names a configured provider). Empty =
	// the main model also coordinates. In the two-model setup the
	// orchestrator writes the task brief and the task_model worker
	// executes it in an isolated context.
	OrchestratorModel string `toml:"orchestrator_model"`

	// DarwinParallel controls whether Darwin best-of-N spawns its
	// agents concurrently. Tri-state: nil = auto (parallel for cloud
	// backends, sequential for local ones, decided by the base URL),
	// explicit true forces parallel, explicit false forces sequential.
	// The override exists for a self-hosted server behind a public
	// address (auto would misread it as cloud) or to force sequential.
	DarwinParallel *bool `toml:"darwin_parallel"`

	// DarwinModels optionally gives Darwin best-of-N candidates their own
	// models, assigned round-robin ("model" or "provider/model", same forms
	// as task_model). Mixing a local and a cloud model gives more diverse
	// attempts. Empty = every candidate uses the active model.
	DarwinModels []string `toml:"darwin_models"`

	// DarwinJudgeModel picks the model that judges Darwin candidates. Same
	// forms as task_model. Empty = the active model judges.
	DarwinJudgeModel string `toml:"darwin_judge_model"`

	// DarwinPoolSize fixes how many Darwin best-of-N candidates run.
	// 0 (default) = the model decides via pool_size (default 3); 1..10 =
	// fixed, the model's pool_size is ignored. Values above 10 clamp.
	DarwinPoolSize int `toml:"darwin_pool_size"`

	// DarwinAutoMerge lets the darwin tool merge the winner into the current
	// branch without asking. Nil/false (default) = never: the winner stays on
	// its own branch for review and a manual merge.
	DarwinAutoMerge *bool `toml:"darwin_auto_merge"`

	// Darwin exposes the darwin best-of-N tool to the model. Nil/true
	// (default) = available; false = the tool is not registered, so the
	// model cannot start it (the user's /darwin command keeps working).
	Darwin *bool `toml:"darwin"`

	// TaskParallel controls whether MULTIPLE `task` delegations emitted
	// in a single model turn run concurrently. Tri-state: nil = auto
	// (parallel for cloud backends, sequential for local ones, decided
	// by the base URL — one local GPU serializes the requests on a
	// single server slot anyway, N× wall time, and interleaved worker
	// contexts thrash each other's KV cache), explicit true forces
	// parallel, explicit false forces sequential. Forcing parallel on a
	// local backend prints a runtime warning. The override exists for a
	// self-hosted server behind a public address or a forced choice.
	TaskParallel *bool `toml:"task_parallel"`

	// BackgroundWake: what happens when a task{async:true} worker finishes
	// after the coordinator's turn has ended. "each" (default) starts an
	// automatic turn for every completion (close completions are batched),
	// "all" waits until no background worker is running, "off" keeps the
	// report for the next user message.
	BackgroundWake string `toml:"background_wake"`
	// BackgroundWakeDebounceMS batches completions arriving within this
	// window into one automatic turn; 0 = 1500 ms.
	BackgroundWakeDebounceMS int `toml:"background_wake_debounce_ms"`
	// BackgroundWakeMaxAuto caps consecutive automatic turns that made no
	// progress (no worker started/resumed, no file change, command or goal
	// update); further reports wait for the next message or the GUI's
	// Resume button. A turn with progress restores the budget. 0 = 20.
	BackgroundWakeMaxAuto int `toml:"background_wake_max_auto"`
	// BackgroundWakeDelegate lets automatic turns (no user message) hand the
	// next planned task to a freed worker slot. nil = default (on); false =
	// automatic turns only report and propose. Hard limits stay either way:
	// no repeat of a failed/interrupted/stopped worker's task (by goal, not
	// wording), no resume of a stopped worker, worker limits, the wake cap.
	BackgroundWakeDelegate *bool `toml:"background_wake_delegate"`
	// CommandTimeoutMS is the default wall-clock limit of one ctx_execute
	// command (a build, a test run) when the model passes no timeout_ms.
	// The process is killed when it runs out and the model gets a clear
	// message. nil/0 = built-in default (DefaultCommandTimeoutMS, 30 min);
	// -1 = no limit (only Stop ends a hung command).
	CommandTimeoutMS int `toml:"command_timeout_ms"`
	// CheckpointExclude adjusts what checkpoints skip besides .gitignore and
	// the built-in build caches/outputs (node_modules, .zig-cache, zig-out,
	// zig-global, target, build, dist, .gradle, __pycache__, .venv, ...):
	// "name" or "dir/sub/" adds a directory, a pattern with * adds a
	// gitignore line, "!name" checkpoints a built-in name again.
	CheckpointExclude []string `toml:"checkpoint_exclude,omitempty"`

	// CachePrompt hints local llama.cpp-family servers to reuse the KV
	// prompt cache across turns (`"cache_prompt": true` in the request).
	// Tri-state: nil = auto (sent to local/private hosts, never to cloud
	// endpoints that reject unknown fields), explicit true/false forces
	// it. Applies to providers built after startup; the active provider
	// keeps its resolved value for the session.
	CachePrompt *bool `toml:"cache_prompt"`

	// SlotCache persists llama.cpp slot KV state across SuperCli
	// sessions (POST /slots/{id}?action=save|restore), so resuming a
	// session prefills against the saved cache instead of re-evaluating
	// the whole history. Requires the server to run with
	// `--slot-save-path <dir>`. Tri-state: nil = auto (attempted on
	// local/private hosts only, silently disabled after the first
	// unsupported/failed call), explicit true forces it for a
	// self-hosted server behind a public address, explicit false turns
	// it off entirely. Cloud endpoints are never probed.
	SlotCache *bool `toml:"slot_cache"`

	// Navigator selects how the pre-request route (chat/advisor/
	// coordinator) is decided: "on" runs the navigator model every user
	// turn; "off" skips it entirely (always coordinator — safe for
	// scripted use); "auto" (default) is keyword-first and never pays the main
	// model for ambiguity (safe coordinator fallback). When the TUI
	// already has a separate task/draft provider, auto may classify there.
	// Empty = built-in default ("auto").
	Navigator string `toml:"navigator"`

	// StableToolset (thin tool protocol only) keeps the request
	// `tools` list fixed for the whole session: tools activated
	// via tool_search are NOT promoted into the schema-carrying
	// set (their schema still reaches the model as the tool_search
	// result text, and execution is by name). Chat templates
	// serialize `tools` at the very start of the prompt, so a
	// stable list preserves the server-side KV prompt cache across
	// activations. Tri-state: nil = built-in default, explicit
	// true/false overrides.
	StableToolset *bool `toml:"stable_toolset"`

	// ContextTailPinning keeps every provider request append-only: the
	// per-request trailing context (date/time, live context, run hints) is
	// sent once and stays where it was sent; a changed tail is appended
	// instead of moving the old one. Hosted prompt caches then reuse the
	// whole previous request. Tri-state: nil = built-in default (on),
	// false restores the legacy "rebuild the tail at the end" placement.
	ContextTailPinning *bool `toml:"context_tail_pinning"`

	// TaskMaxSteps is an optional step budget of one delegated worker run
	// (the `task` tool). 0 = no budget (only the internal crash-safety
	// backstop). Reaching it pauses the worker; it can be continued. Only
	// applied when a spec does not set its own step budget.
	TaskMaxSteps int `toml:"task_max_steps"`

	// TaskMaxMinutes is an optional time budget of one delegated worker
	// run in minutes. 0 = no budget. Reaching it pauses the worker.
	TaskMaxMinutes int `toml:"task_max_minutes,omitzero"`

	// MaxParallelAgents caps how many delegated workers run at the same
	// time. nil = auto (AutoParallelAgents: CPU, RAM, recent 429s); 0 = no limit.
	// High values multiply cost and provider rate limits (HTTP 429), and a
	// local LM Studio server answers one request at a time anyway.
	MaxParallelAgents *int `toml:"max_parallel_agents,omitempty"`
	// MaxParallelAgentsPerProvider optionally caps running workers per
	// provider name (e.g. {"lmstudio" = 1}); absent or 0 = no own cap.
	MaxParallelAgentsPerProvider map[string]int `toml:"max_parallel_agents_per_provider,omitempty"`

	// TaskModel routes delegated `task` workers to a different model
	// than the coordinator. Two forms, matching existing conventions:
	// "model-id" keeps the coordinator's transport and swaps only the
	// model (draft_model style); "providerName/model-id" resolves a
	// configured [[providers]] entry by name (council label style), so
	// the worker runs against that provider's host/key. Empty = workers
	// inherit the coordinator's provider (unchanged behaviour, zero
	// cost). When the worker backend cannot be built or is unreachable,
	// delegation falls back to the coordinator's provider with a single
	// warning line — never a hard error.
	TaskModel string `toml:"task_model"`

	// TaskReasoningEffort overrides reasoning effort for delegated workers only.
	// Empty inherits the main model's global reasoning_effort.
	TaskReasoningEffort string `toml:"task_reasoning_effort"`

	// Codex fast mode (service_tier "priority") per role: nil follows the
	// per-model setting of the main chat (codex_fast_models), true/false
	// switch it on/off for that role's requests to every model that offers
	// the tier (llm.CodexFastRole). Workers, advisor, post-work review (and
	// draft verdicts), Darwin, consult, context compaction.
	TaskFastMode    *bool `toml:"task_fast_mode,omitempty"`
	AdvisorFastMode *bool `toml:"advisor_fast_mode,omitempty"`
	ReviewFastMode  *bool `toml:"review_fast_mode,omitempty"`
	DarwinFastMode  *bool `toml:"darwin_fast_mode,omitempty"`
	ConsultFastMode *bool `toml:"consult_fast_mode,omitempty"`
	CompactFastMode *bool `toml:"compact_fast_mode,omitempty"`

	// Purpose-specific effort overrides; empty inherits global reasoning_effort.
	AdvisorReasoningEffort string `toml:"advisor_reasoning_effort"`
	ReviewReasoningEffort  string `toml:"review_reasoning_effort"`
	DarwinReasoningEffort  string `toml:"darwin_reasoning_effort"`

	// QueueMerge automatically combines pending GUI messages after a reply. Empty means off.
	QueueMerge string `toml:"queue_merge"`

	// AdvisorModel routes `task` calls with advise:true (a read-only
	// second opinion) to a separate model, e.g. a cloud model advising a
	// local coordinator. Same forms as task_model. Empty = the advisor
	// uses the normal worker backend.
	AdvisorModel string `toml:"advisor_model"`

	// ReviewModel turns on post-hoc review in batch runs: after the main
	// model finishes a file-changing task, this (stronger) model judges the
	// changes plus verify_commands evidence in ONE tool-free call — accept,
	// revise (the main model gets another pass) or takeover. Same forms as
	// task_model. Empty = no review (unchanged behaviour, zero cost).
	ReviewModel string `toml:"review_model"`

	// ReviewMaxRounds caps revise passes sent back to the main model. 0 = 1.
	ReviewMaxRounds int `toml:"review_max_rounds"`

	// ReviewTakeover lets review_model finish the task itself when the
	// verdict is takeover or revise rounds are exhausted. nil/false = the
	// result is reported but not taken over.
	ReviewTakeover *bool `toml:"review_takeover"`

	// ReviewHandoffAfter (Go duration, e.g. "8m") stops a main model that
	// is still working after this long and hands the same conversation to
	// review_model. Needs review_takeover. Empty = no time handoff.
	ReviewHandoffAfter string `toml:"review_handoff_after"`

	// CompactModel optionally routes context summaries to a separate model or
	// host so compaction does not evict the coordinator's local KV cache. It
	// accepts the same forms as task_model: "model-id" keeps the active
	// transport, while "providerName/model-id" selects a configured provider.
	// Empty preserves the current behaviour and uses the active chat model.
	CompactModel string `toml:"compact_model"`

	// TaskMaxTokens is an optional token budget of a delegated worker
	// (input+output across turns). Once a turn pushes the running total
	// past it, the worker is paused (not failed) with its partial report;
	// a resume grants a new budget. 0 = no token budget.
	TaskMaxTokens int64 `toml:"task_max_tokens"`

	// DraftVerify turns on the draft-verify ladder for delegated `task`
	// work that changes files: the worker DRAFTS the change (on task_model
	// when set, else the coordinator's host), an objective sieve
	// (verify_commands) runs for free, then the coordinator's big model
	// issues a verdict on the DIFF and the sieve evidence — accept, revise
	// (bounded rounds), or take over. Tri-state: nil = built-in default
	// (OFF, byte-identical behaviour), explicit true/false overrides. The
	// ladder is only worth it against a small task_model; a red sieve at
	// zero token cost is the main win. Set at runtime via /draftverify.
	DraftVerify *bool `toml:"draft_verify"`

	// VerifyCommands is the objective sieve run after a draft: each entry
	// is a full command line executed in the sandbox root, in order; the
	// first non-zero exit is the RED evidence. Example:
	// ["go build ./...", "go test ./..."]. Empty = the verdict runs on the
	// diff alone (weaker, but still catches nothing-changed drafts). Only
	// consulted when draft_verify is on.
	VerifyCommands []string `toml:"verify_commands"`

	// DraftVerifyMaxRounds caps REVISE round-trips before the big model
	// takes over — the anti-ping-pong bezpiecznik. 0 = built-in default (2).
	DraftVerifyMaxRounds int `toml:"draft_verify_max_rounds"`

	// NoopGate skips a batch (-p) run entirely — zero LLM calls —
	// when the working tree manifest (path+size+mtime fingerprint)
	// is identical to the one saved after the last successful run of
	// the SAME prompt. Interactive sessions are never gated (the user
	// typing to the model means they want the model). The gate fails
	// open: any missing/broken manifest just runs normally.
	// Tri-state: nil = built-in default (OFF), explicit true/false
	// overrides.
	NoopGate *bool `toml:"noop_gate"`

	// PreflightRepo appends a compact auto-collected repo-state block
	// (branch/HEAD, pending changes, recent commits, recently modified
	// files; hard token budget) to the FIRST user message of a session
	// and to every delegated worker's briefing, so the model does not
	// spend its first turns rediscovering the repo. Uses the git binary
	// when available; pure-Go mtime fallback otherwise — git is never
	// required. The block rides the variable side of the prompt, never
	// the system prefix (KV-cache safe). Tri-state: nil = built-in
	// default (ON), explicit true/false overrides.
	PreflightRepo *bool `toml:"preflight_repo"`

	// ContextWindow overrides the model's context window
	// (tokens) for auto-compaction. 0 = resolve from
	// provider metadata / learned limits / default.
	ContextWindow int `toml:"context_window"`

	// PruneProtectTokens sizes the freshest tool-result tail
	// (estimated tokens) that the zero-LLM context prune keeps
	// verbatim; older tool results are replaced in place with a
	// short marker once the context estimate crosses 60% of the
	// window AND at least 25% of it can be reclaimed in one batch.
	// 0 = scale automatically with the active model window (1/16, clamped
	// to 2048..65536). Negative disables pruning.
	PruneProtectTokens int `toml:"prune_protect_tokens"`

	// CompletionCheck turns on the one-time completion check before a Run
	// finishes: after edits to several files, or when the reply itself says
	// part of the request is unfinished, the model is asked once to search
	// for leftovers and finish (or report exactly what is blocked). nil = on;
	// false disables it. Read through CompletionCheckOr.
	CompletionCheck *bool `toml:"completion_check"`

	// NameCheck turns on the verify-before-use check at the start of a
	// coordinator Run: code-like names in the request (files, config keys,
	// functions, flags) are looked up in the workspace, and the ones that do
	// not exist are listed for the model so it reports them instead of
	// inventing them or editing a look-alike. nil = on; false disables it.
	// Read through NameCheckOr.
	NameCheck *bool `toml:"name_check"`

	// ComputeHint adds one request-tail line asking to compute exact
	// aggregates (counts, totals, percentiles, top-N, sorting, graph
	// cycles) with a script. nil = on; false disables it. Read through
	// ComputeHintOr.
	ComputeHint *bool `toml:"compute_hint"`

	// MemoryBriefingTokens caps the session-start memory briefing
	// (user preferences + recent session-journal entries) injected
	// into the system prompt. It is a HARD budget: preferences and
	// the freshest journal lines are packed until the cap is hit,
	// the rest stays in the DB for recall. 0 = built-in default
	// (700 for normal tiers, 300 for the small tier).
	MemoryBriefingTokens int `toml:"memory_briefing_tokens"`

	// Memory is the [memory] section: the persistent-memory master switch
	// (enabled, default on). See MemoryConf and EffectiveMemory.
	Memory MemoryConf `toml:"memory,omitempty"`

	// Debug logging.
	Debug bool `toml:"debug"`

	// AllowAll grants full filesystem access, skipping
	// the sandbox boundary check. File operations can
	// reach any directory (sensitive system paths are
	// still blocked). Same as --allow-all flag.
	AllowAll bool `toml:"allow_all"`

	// CodexAuth configures ChatGPT-subscription ("Codex")
	// OAuth login. All fields optional; compiled-in defaults
	// match the OpenAI Codex CLI reference values.
	CodexAuth CodexAuthConf `toml:"codex_auth"`

	// WebSearch configures the web_search tool. Optional;
	// the default engine (duckduckgo) needs no API key.
	WebSearch WebSearchConf `toml:"web_search"`

	// Media generation is explicitly enabled per provider; it never uses the
	// chat provider or an automatic paid fallback.
	MediaGeneration MediaGenerationConf `toml:"media_generation"`
	// Headless scope is loaded only by LoadHeadless, never merged from projects.
	Headless HeadlessConf `toml:"headless"`
	// Approvals policy is loaded only by LoadApprovals, never merged from projects.
	Approvals ApprovalsConf `toml:"approvals"`

	// Council configures the /council roster (F12).
	// Empty = fall back to the auto-assembled
	// cheapest-N council.
	Council CouncilConf `toml:"council"`

	// Mcp configures external MCP servers. Each
	// [mcp.servers.<name>] section spawns a stdio MCP server
	// whose tools are registered as mcp_<name>_<tool>
	// (discoverable via tool_search, not always-on).
	Mcp McpConf `toml:"mcp"`
}

// McpConf is the [mcp] section of config.toml.
type McpConf struct {
	// ImageMode is the global visibility of MCP images: "model" (default:
	// sent to the model + preview), "preview" (user preview only) or "file".
	ImageMode string                   `toml:"image_mode,omitempty"`
	Servers   map[string]McpServerConf `toml:"servers"`
}

// McpServerConf is one [mcp.servers.<name>] entry.
//
// Example:
//
//	[mcp.servers.context7]
//	command = "npx"
//	args = ["-y", "@upstash/context7-mcp"]
//	[mcp.servers.context7.env]
//	CONTEXT7_API_KEY = "..."
type McpServerConf struct {
	AllowedTools []string          `toml:"allowed_tools"`
	Command      string            `toml:"command"`
	Args         []string          `toml:"args"`
	Env          map[string]string `toml:"env"`
	// ImageMode overrides [mcp] image_mode for this server.
	ImageMode string `toml:"image_mode,omitempty"`
}

// CouncilConf is the [council] section of config.toml.
// Models is the saved roster for /council: entries are
// "providerName/modelID" (preferred) or bare model IDs.
// The /council picker overwrites this with the user's
// last selection, so it doubles as the persisted default.
type CouncilConf struct {
	Models []string `toml:"models"`
}

// WebSearchConf is the [web_search] section of config.toml.
// Engine: "duckduckgo" (default, no key), "brave", "tavily", "exa" or
// "searxng". BaseURL is required only for SearXNG.
// APIKey is required for brave/tavily/exa; env vars BRAVE_API_KEY /
// TAVILY_API_KEY / EXA_API_KEY are used as fallbacks.
//
// Hosted optionally answers searches with a provider's own web search tool
// and falls back to the engines above on any failure: "off" (default),
// "openai", "xai" or "auto" (the first of those with a key). HostedAPIKey
// defaults to OPENAI_API_KEY / XAI_API_KEY, then to a configured provider
// for that API; HostedModel and HostedBaseURL default per provider.
type WebSearchConf struct {
	Engine        string `toml:"engine"`
	APIKey        string `toml:"api_key"`
	BaseURL       string `toml:"base_url"`
	Hosted        string `toml:"hosted,omitempty"`
	HostedModel   string `toml:"hosted_model,omitempty"`
	HostedAPIKey  string `toml:"hosted_api_key,omitempty"`
	HostedBaseURL string `toml:"hosted_base_url,omitempty"`
}

// CodexAuthConf is the [codex_auth] section of config.toml.
// Empty fields fall back to the compiled-in defaults
// (codexauth.DefaultClientID / DefaultIssuer / DefaultBackendURL).
type CodexAuthConf struct {
	// ClientID is the OAuth public client id.
	ClientID string `toml:"client_id"`
	// Issuer hosts /oauth/authorize and /oauth/token
	// (default https://auth.openai.com).
	Issuer string `toml:"issuer"`
	// BackendURL is the ChatGPT backend Codex API root
	// (default https://chatgpt.com/backend-api/codex).
	BackendURL string `toml:"backend_url"`
}

// ProviderConf is a named provider entry in config.toml.
type ProviderConf struct {
	Name         string   `toml:"name"`
	Type         string   `toml:"type"` // "openai", "responses", "anthropic", "claude", "codex", "opencode", "echo"
	BaseURL      string   `toml:"base_url"`
	APIKey       string   `toml:"api_key"`
	Model        string   `toml:"model"`
	CachedModels []string `toml:"cached_models,omitempty"` // last successful /models result; keeps offline servers selectable
	Disabled     bool     `toml:"disabled,omitempty"`      // keep configuration but exclude from scans/model picker
	// RequestsPerMinute caps request starts to this endpoint (base_url),
	// shared by every parallel worker of the process; 0 = the global
	// requests_per_minute (itself 0 = off by default).
	RequestsPerMinute int `toml:"requests_per_minute,omitzero"`
}

// ModelTierConf is a [[model_tiers]] entry: a glob pattern on
// the model name plus the tier ("small" or "big") it forces.
type ModelTierConf struct {
	Pattern string `toml:"pattern"`
	Tier    string `toml:"tier"`
}

// ModelPriceConf allows manual price overrides.
type ModelPriceConf struct {
	Provider        string  `toml:"provider,omitempty"` // empty = legacy/global
	Model           string  `toml:"model"`
	InputCost       float64 `toml:"input_cost"`        // per 1M tokens
	CachedInputCost float64 `toml:"cached_input_cost"` // per 1M tokens; 0 = unknown
	OutputCost      float64 `toml:"output_cost"`       // per 1M tokens
}

// LoadToml reads a config.toml at the given path. Returns
// an empty TomlConfig on missing file (not an error).
func LoadToml(path string) (TomlConfig, error) {
	var cfg TomlConfig
	if path == "" {
		return cfg, nil
	}
	if _, err := os.Stat(path); err != nil {
		return cfg, nil // missing file (or directory) is OK
	}
	data, err := readConfigFile(path)
	if err != nil {
		return cfg, fmt.Errorf("config: load %s: %w", path, err)
	}
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return cfg, fmt.Errorf("config: load %s: %w", path, err)
	}
	return cfg, nil
}

// sanitizeAPIKey strips control characters (NUL, CR, LF, ...)
// and surrounding whitespace from an API key. Keys corrupted by
// terminal paste artifacts (e.g. UTF-16 clipboard NUL padding)
// must never be persisted: a NUL-prefixed key is silently invalid
// for HTTP Authorization headers and survives every config
// round-trip (SaveActiveConfig, SetPrice, hidden-models saves).
func sanitizeAPIKey(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// SaveToml writes a TomlConfig to path, creating directories.
// Provider API keys are sanitized so paste artifacts (NULs,
// CR/LF) can never be persisted to disk.
func SaveToml(path string, cfg TomlConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	for i := range cfg.Providers {
		cfg.Providers[i].APIKey = sanitizeAPIKey(cfg.Providers[i].APIKey)
	}
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	return writeTomlAtomic(path, buf.Bytes())
}

// writeTomlAtomic replaces config.toml in one step (internal/system/atomicfile):
// a reader (a turn reading its configuration, another load-modify-save)
// always sees the old or the new complete file. Under load the old version
// gave up waiting for readers after 0.5 s and then wrote the file in place,
// so readers saw it empty or half-written (thousands of times in a test).
// Now a file that stays locked fails the save and keeps the old config.
func writeTomlAtomic(path string, data []byte) error {
	return atomicfile.WriteFile(path, data, 0o600)
}

// FindTomlPaths returns the global and project config.toml paths.
// dataDir is the resolved SuperCli data directory (portable default:
// supercli-data next to the executable); the global config lives
// directly inside it. The project config stays a per-workspace
// override at <cwd>/.supercli/config.toml.
func FindTomlPaths(dataDir, cwd string) (global, project string) {
	global = filepath.Join(dataDir, "config.toml")
	if cwd != "" {
		p := filepath.Join(cwd, ".supercli", "config.toml")
		if filepath.Clean(p) != filepath.Clean(global) {
			project = p
		}
	}
	return
}

// mergeToml applies non-zero values from `src` onto `dst`.
// src takes precedence; zero/empty values in src are skipped.

// WakeDelegate reports whether automatic turns may start workers (default on).
func (c *TomlConfig) WakeDelegate() bool {
	return c == nil || c.BackgroundWakeDelegate == nil || *c.BackgroundWakeDelegate
}

// DefaultCommandTimeoutMS bounds one command when nothing is configured.
const DefaultCommandTimeoutMS = 30 * 60 * 1000

// CommandTimeout returns the default ctx_execute limit in milliseconds;
// 0 means no limit.
func (c *TomlConfig) CommandTimeout() int {
	if c == nil || c.CommandTimeoutMS == 0 {
		return DefaultCommandTimeoutMS
	}
	if c.CommandTimeoutMS < 0 {
		return 0
	}
	return c.CommandTimeoutMS
}

// BackgroundWakeSettings returns the background wake-up policy (zero = defaults).
func (c *TomlConfig) BackgroundWakeSettings() (mode string, debounceMS, maxAuto int) {
	if c == nil {
		return "", 0, 0
	}
	return c.BackgroundWake, c.BackgroundWakeDebounceMS, c.BackgroundWakeMaxAuto
}
