// Package webgui serves a local, dark-themed web GUI for SuperCli.
//
// It reuses the existing core packages (agent loop, providers,
// sessions, credits, goals, memory) through their public APIs, so
// the GUI is a real front-end over the same engine the TUI drives —
// not a mock. The server is pure net/http + embedded assets; no CGO,
// no new dependencies, keeping the single-binary, portable contract.
package webgui

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"supercli/internal/account/codexauth"
	"supercli/internal/agent"
	"supercli/internal/assembly"
	"supercli/internal/checkpoint"
	"supercli/internal/llm"
	"supercli/internal/llm/providers"
	"supercli/internal/system/config"
	"supercli/internal/system/execution"
	"supercli/internal/system/preflight"
	"supercli/internal/tools"
)

func (e *Engine) wireTaskTool(loop *agent.Loop, reg *tools.Registry, prov llm.Provider, caps *llm.CapabilityRegistry, home string, tc config.TomlConfig, turns ...*checkpoint.Turn) error {
	subReg := agent.NewSubAgentRegistry()
	agent.MustRegisterAll(subReg, agent.BuiltinSubAgents())
	at, err := agent.NewAgentTool(subReg, loop, reg, prov, caps,
		func(cfg agent.LoopConfig) (*agent.Loop, error) { return agent.NewLoop(cfg) })
	if err != nil {
		return fmt.Errorf("wire task delegation: %w", err)
	}
	at.Workers = e.workers
	// max_parallel_agents (nil = default 6, 0 = unlimited) and the optional
	// per-provider caps apply to the next worker start.
	e.workers.SetConcurrencyLimits(tc.MaxParallelAgents, tc.MaxParallelAgentsPerProvider)
	e.mu.RLock()
	coordinatorCfg := e.cfg
	e.mu.RUnlock()
	at.CoordinatorProviderName = e.providerNameForConfig(coordinatorCfg)
	at.MaxSteps = tc.TaskMaxSteps
	at.MaxTokens = tc.TaskMaxTokens
	at.WorkerReasoningEffort = tc.TaskReasoningEffort
	at.WorkerFastMode = tc.TaskFastMode
	at.AdvisorReasoningEffort = tc.AdvisorReasoningEffort
	if wp, workerCfg := e.taskWorkerProvider(tc); wp != nil {
		// wp is metered by the factory (purpose "task"); the
		// per-session usage sink rides the run context, so no extra
		// wrapper is stacked here.
		at.WorkerProvider = wp
		if workerCfg != nil {
			at.WorkerContextProvider = e.providerNameForConfig(*workerCfg)
			at.WorkerProviderName = at.WorkerContextProvider
			hoist := strings.EqualFold(strings.TrimSpace(os.Getenv("SUPERCLI_CATALOG_HOIST")), "true") || strings.TrimSpace(os.Getenv("SUPERCLI_CATALOG_HOIST")) == "1"
			profile := execution.Resolve(*workerCfg, tc, caps, hoist)
			at.WorkerProfile = &profile
			parallel, warnLocal := execution.Parallel(workerCfg.BaseURL, tc.TaskParallel)
			loop.SetTaskParallelPolicy(parallel, warnLocal)
		}
	}
	// advisor_model: advise:true calls run on their own backend (nil =
	// the worker/coordinator provider, as before).
	if ap := e.advisorProvider(tc); ap != nil {
		at.AdvisorProvider = ap
	}
	at.AdvisorOff = config.AdvisorDisabled(tc)
	at.VerifyCommands = tc.VerifyCommands
	at.PrefillProfiles = e.prefillProfiles
	if tc.PreflightRepo == nil || *tc.PreflightRepo {
		at.PreflightContext = func(ctx context.Context) string {
			return preflight.BuildContext(ctx, home, preflight.Options{Layout: true})
		}
	}
	deps := &assembly.Deps{Provided: map[string]tools.Tool{
		"task":         at.Spec(),
		"send_message": agent.NewSendMessageToolFor(at).Spec(),
		"task_stop":    agent.NewTaskStopTool(at.Workers).Spec(),
		// Discoverable: the user asks the coordinator to grant automatic
		// resumes for this conversation (auto_resume_workers).
		"worker_auto_resume": agent.NewAutoResumeTool(at).Spec(),
		// Workers take the conversation's bench slot to measure performance.
		"bench_slot": agent.BenchSlotTool{}.Spec(),
	}}
	if len(turns) > 0 && turns[0] != nil {
		deps.Checkpoint = turns[0].Wrap
	}
	assembly.Register(reg, append(assembly.Delegation(assembly.SurfaceWeb, true), assembly.Entry{Tool: "worker_auto_resume"}, assembly.Entry{Tool: "bench_slot"}), deps)
	// The engine retains workers across fresh parent loops; their continuation
	// must remain callable through the stable dispatcher on later user turns.
	if len(at.Workers.List()) > 0 {
		reg.ActivateDiscovered("send_message")
	}
	return nil
}

// tomlConfig returns the merged (global + project) config.toml view,
// degrading to the zero value when nothing is on disk.
func (e *Engine) tomlConfig() config.TomlConfig {
	return e.tomlConfigAt(e.Home())
}

func (e *Engine) tomlConfigAt(home string) config.TomlConfig {
	tc, err := config.ResolveConfig(e.dataDir, home, "")
	if err != nil {
		return config.TomlConfig{}
	}
	return tc
}

// preflightBlock builds the repo-state block for the current sandbox
// root when preflight_repo is enabled (nil = built-in default ON).
// Returns the block and its token estimate; empty when disabled or when
// the directory yields nothing worth sending.
func (e *Engine) preflightBlock() (string, int) {
	return e.preflightBlockAt(e.Home())
}

func (e *Engine) preflightBlockAt(home string) (string, int) {
	return e.preflightBlockAtContext(context.Background(), home)
}

func (e *Engine) preflightBlockAtContext(ctx context.Context, home string) (string, int) {
	e.mu.RLock()
	officeProfile := strings.EqualFold(strings.TrimSpace(e.appProfile), "nestcafe")
	e.mu.RUnlock()
	if officeProfile {
		return "", 0
	}
	tc := e.tomlConfigAt(home)
	if tc.PreflightRepo != nil && !*tc.PreflightRepo {
		return "", 0
	}
	block := preflight.BuildContext(ctx, home, preflight.Options{Layout: true})
	if block == "" {
		return "", 0
	}
	return block, preflight.EstimateTokens(block)
}

// taskWorkerProvider maps the task_model knob onto a worker backend,
// mirroring the CLI's resolveTaskWorkerConfig: "model-id" keeps the
// coordinator's transport and swaps only the model; "provider/model"
// resolves a configured [[providers]] entry by name. Nil = workers
// inherit the coordinator's provider (task_model unset, unresolvable,
// or naming the coordinator's own backend).
func (e *Engine) taskWorkerProvider(tc config.TomlConfig) (llm.Provider, *config.Config) {
	worker := e.taskWorkerConfig(tc)
	if worker == nil {
		return nil, nil
	}
	return e.buildWorker(*worker)
}

// advisorProvider builds the advisor_model override (metered, purpose
// "advisor"); nil when unset, unresolvable or failing to build.
func (e *Engine) advisorProvider(tc config.TomlConfig) llm.Provider {
	if config.AdvisorDisabled(tc) {
		return nil
	}
	cfg := e.modelOverrideConfig(tc, tc.AdvisorModel)
	if cfg == nil || cfg.Normalize() != nil {
		return nil
	}
	ap, err := e.factory.Build(*cfg, llm.PurposeAdvisor)
	if err != nil {
		return nil
	}
	return ap
}

// postReviewConfig builds the interactive post-work review (review_model,
// metered purpose "verdict"); nil when off, unresolvable or failing to
// build — never a fallback to another model.
func (e *Engine) postReviewConfig(tc config.TomlConfig) *agent.PostReviewConfig {
	if config.ReviewDisabled(tc) {
		return nil
	}
	cfg := e.modelOverrideConfig(tc, tc.ReviewModel)
	if cfg == nil || cfg.Normalize() != nil {
		return nil
	}
	rp, err := e.factory.Build(*cfg, llm.PurposeVerdict)
	if err != nil || rp == nil {
		log.Printf("review_model: provider %q build failed: %v — review disabled", tc.ReviewModel, err)
		return nil
	}
	return &agent.PostReviewConfig{Provider: rp, ReasoningEffort: tc.ReviewReasoningEffort, VerifyCommands: tc.VerifyCommands, MaxRounds: tc.ReviewMaxRounds}
}

// compactProviderResolver snapshots the optional backend for this loop without
// constructing it on ordinary turns. The factory resolves a real, metered
// provider only when the summarizer is actually called.
func (e *Engine) compactProviderResolver(tc config.TomlConfig, coordinator config.Config, main llm.Provider) func(context.Context) (llm.Provider, error) {
	cfg := modelOverrideConfigFor(tc, strings.TrimSpace(tc.CompactModel), coordinator)
	if cfg == nil {
		return nil
	}
	e.mu.RLock()
	f := e.factory
	e.mu.RUnlock()
	// Construction may update capabilities shared with the active transport.
	// Keep the old order for an aliased model and for gateway discovery, which
	// can register every /models entry rather than only the selected side model.
	// Codex also snapshots mutable auth options/account pools at construction;
	// Zen catalog discovery still has a legacy non-context API. Preserve both
	// existing eager boundaries instead of moving them into live compaction.
	if cfg.Provider == config.ProviderOpencode || cfg.Provider == config.ProviderCodex ||
		llm.IsOpenCodeZenBaseURL(cfg.BaseURL) || cfg.Model == coordinator.Model || (main != nil && cfg.Model == main.Name()) {
		p, err := f.Build(*cfg, llm.PurposeCompact)
		if err != nil || p == nil {
			return nil
		}
		return func(ctx context.Context) (llm.Provider, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return p, nil
		}
	}
	return f.ProviderResolver(*cfg, llm.PurposeCompact)
}

// taskWorkerConfig resolves the task_model knob to a worker config
// WITHOUT building a provider, so the usage sink can label worker
// calls with the right identity cheaply. Nil = workers inherit the
// coordinator's backend.
func (e *Engine) taskWorkerConfig(tc config.TomlConfig) *config.Config {
	return e.modelOverrideConfig(tc, tc.TaskModel)
}

func (e *Engine) modelOverrideConfig(tc config.TomlConfig, ref string) *config.Config {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	e.mu.RLock()
	coordinator := e.cfg
	e.mu.RUnlock()
	return modelOverrideConfigFor(tc, ref, coordinator)
}

func modelOverrideConfigFor(tc config.TomlConfig, ref string, coordinator config.Config) *config.Config {
	if ref == "" {
		return nil
	}
	worker := coordinator
	coordinatorModel := coordinator.Model
	coordinatorBaseURL := coordinator.BaseURL
	if name, model, found := strings.Cut(ref, "/"); found {
		for _, p := range tc.Providers {
			if p.Name != name {
				continue
			}
			worker.Provider = p.Type
			worker.BaseURL = p.BaseURL
			worker.APIKey = p.APIKey
			worker.Model = model
			if worker.Model == "" {
				worker.Model = p.Model
			}
			if worker.Model == "" || (worker.Model == coordinatorModel && worker.BaseURL == coordinatorBaseURL) {
				return nil
			}
			return &worker
		}
	}
	worker.Model = ref
	if worker.Model == coordinatorModel {
		return nil
	}
	return &worker
}

// buildWorker constructs the override provider through the factory
// (metered, purpose "task"), degrading to nil (= inherit the
// coordinator's backend) on any build failure.
func (e *Engine) buildWorker(cfg config.Config) (llm.Provider, *config.Config) {
	if err := cfg.Normalize(); err != nil {
		return nil, nil
	}
	wp, err := e.factory.Build(cfg, llm.PurposeTask)
	if err != nil {
		return nil, nil
	}
	return wp, &cfg
}

// providerManager returns a freshly reloaded provider manager over
// the current SuperCli config.toml. It is cheap and keeps web state in
// sync with changes made by the TUI or by this GUI.
func (e *Engine) providerManager() *providers.Manager {
	m := providers.NewManager(e.dataDir)
	tc, _ := config.ResolveConfig(e.dataDir, e.Home(), "")
	m.SetCodexAuthOptions(codexauth.Options{ClientID: tc.CodexAuth.ClientID, Issuer: tc.CodexAuth.Issuer, BackendURL: tc.CodexAuth.BackendURL})
	_, projectPath := config.FindTomlPaths(e.dataDir, e.Home())
	m.SetActiveConfigPath(projectPath)
	m.Reload()
	m.LoadHiddenState()
	return m
}

// SwitchModel activates a provider/model pair for future web runs and
// persists the choice ONLY in the web GUI's own state
// (webgui-settings.json), never in the global config.toml. The CLI's
// default_model is deliberately left alone: a model picked in the
// browser must not silently become the CLI default (that is what
// SetCLIDefault is for, as an explicit user action). providerName may
// be empty; in that case the capability registry's provider hint is
// used when possible.
func (e *Engine) SwitchModel(modelID, providerName string) error {
	return e.SwitchModelContext(context.Background(), modelID, providerName)
}

// SwitchModelContext keeps discovery bounded and lets the browser cancel its
// wait before the new selection is committed.
func (e *Engine) SwitchModelContext(ctx context.Context, modelID, providerName string) error {
	if modelID == "" {
		return fmt.Errorf("model is empty")
	}
	m := e.providerManager()
	if providerName == "" {
		providerName = e.caps.Provider(modelID)
	}
	e.mu.RLock()
	cfg := e.cfg
	e.mu.RUnlock()
	cfg.Model = modelID
	found := false
	for _, pc := range m.Configured() {
		if pc.Name == providerName {
			if pc.Disabled {
				return fmt.Errorf("provider %q is disabled", providerName)
			}
			found = true
			cfg.Provider = pc.Type
			cfg.BaseURL = pc.BaseURL
			cfg.APIKey = pc.APIKey
			break
		}
	}
	if providerName != "" && !found {
		return fmt.Errorf("provider %q is not configured", providerName)
	}
	if err := cfg.Normalize(); err != nil {
		return err
	}
	tc, _ := config.ResolveConfig(e.dataDir, e.Home(), "")
	e.factory.SetCodexAuthOptions(codexauth.Options{ClientID: tc.CodexAuth.ClientID, Issuer: tc.CodexAuth.Issuer, BackendURL: tc.CodexAuth.BackendURL})
	prov, err := e.factory.BuildChain(cfg, tc, llm.PurposeMain)
	if err != nil {
		return err
	}
	if err := config.RefreshLocalContextWindows(ctx, cfg); err != nil {
		return err
	}
	if err := saveLastModel(e.dataDir, modelID, providerName); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg = cfg
	e.prov = prov
	e.mu.Unlock()
	return nil
}

// SetCLIDefault persists modelID/providerName as the GLOBAL default
// (default_model/default_provider in config.toml) — the value the CLI
// and TUI start with. This is the explicit, opt-in counterpart to
// SwitchModel: it is only reachable through a dedicated UI action, so
// the web GUI never overwrites the CLI default as a side effect of
// normal browsing.
func (e *Engine) SetCLIDefault(modelID, providerName string) error {
	if modelID == "" {
		return fmt.Errorf("model is empty")
	}
	if providerName == "" {
		providerName = e.caps.Provider(modelID)
	}
	return e.providerManager().SaveActiveConfig(modelID, providerName)
}

// Provider construction moved to internal/llm/factory (factory.Default):
// the web GUI and the CLI now share one construction table, and every
// provider built here comes out metered via Engine.factory.
