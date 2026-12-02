package app

import (
	"context"
	"log"

	"supercli/internal/agent"
	"supercli/internal/assembly"
	"supercli/internal/llm"
	"supercli/internal/system/config"
	"supercli/internal/system/execution"
	"supercli/internal/system/preflight"
	"supercli/internal/tools"
)

// agentToolWiring is the config needed to build and register the
// coordinator's task/send_message/task_stop tools.
type agentToolWiring struct {
	loop               *agent.Loop
	registry           *tools.Registry
	provider           llm.Provider
	caps               *llm.CapabilityRegistry
	tomlCfg            config.TomlConfig
	taskWorkerProvider llm.Provider
	taskWorkerCfg      config.Config
	advisorProvider    llm.Provider
	home               string
	delegationOff      bool
	coordinatorMode    bool
	checkpoint         func(tools.Tool) tools.Tool
	// coordinatorProviderName names the coordinator's backend (per-provider
	// worker cap when workers share it).
	coordinatorProviderName string
}

// wireAgentTool builds AgentTool, applies task limits / draft-verify /
// preflight, and registers delegation tools when allowed.
func wireAgentTool(w agentToolWiring) (*agent.AgentTool, error) {
	subReg := agent.NewSubAgentRegistry()
	agent.MustRegisterAll(subReg, agent.BuiltinSubAgents())
	at, err := agent.NewAgentTool(
		subReg,
		w.loop,
		w.registry,
		w.provider,
		w.caps,
		func(cfg agent.LoopConfig) (*agent.Loop, error) {
			return agent.NewLoop(cfg)
		},
	)
	if err != nil {
		return nil, err
	}
	// Worker resource limits (config `task_max_steps` / `task_max_tokens`,
	// both optional). Built-in workers leave their step budget unset, so an
	// explicit task_max_steps applies to every kind; zero uses the shared high
	// runaway safety net. Tokens remain a hard cap (0 = no cap).
	at.MaxSteps = w.tomlCfg.TaskMaxSteps
	at.MaxTokens = w.tomlCfg.TaskMaxTokens
	// max_parallel_agents (nil = default 6, 0 = unlimited) and the optional
	// per-provider caps (max_parallel_agents_per_provider).
	at.Workers.SetConcurrencyLimits(w.tomlCfg.MaxParallelAgents, w.tomlCfg.MaxParallelAgentsPerProvider)
	at.CoordinatorProviderName = w.coordinatorProviderName
	// Model-per-task: hand the worker backend (built above from
	// `task_model`) to the task tool. The lazy ping (first delegation
	// only, 5s cap) is a GET /v1/models probe — cheap and universal for
	// OpenAI-compat hosts; anthropic/codex transports skip it (their
	// model lists need different auth) and just trust the build.
	at.WorkerReasoningEffort = w.tomlCfg.TaskReasoningEffort
	at.WorkerFastMode = w.tomlCfg.TaskFastMode
	at.AdvisorReasoningEffort = w.tomlCfg.AdvisorReasoningEffort
	if w.taskWorkerProvider != nil {
		at.WorkerProvider = w.taskWorkerProvider
		at.WorkerContextProvider = config.RuntimeProviderName(w.tomlCfg, w.taskWorkerCfg)
		at.WorkerProviderName = at.WorkerContextProvider
		profile := execution.Resolve(w.taskWorkerCfg, w.tomlCfg, w.caps, envTruthy("SUPERCLI_CATALOG_HOIST"))
		at.WorkerProfile = &profile
		if u := w.taskWorkerCfg.BaseURL; u != "" &&
			w.taskWorkerCfg.Provider != config.ProviderAnthropic &&
			w.taskWorkerCfg.Provider != config.ProviderClaude &&
			w.taskWorkerCfg.Provider != config.ProviderCodex {
			key := w.taskWorkerCfg.APIKey
			at.WorkerPing = func(pctx context.Context) error {
				_, pingErr := llm.ListProviderModelContexts(pctx, u, key)
				return pingErr
			}
		}
	}
	// advisor_model: advise:true calls run on their own backend (nil =
	// normal worker backend).
	at.AdvisorProvider = w.advisorProvider
	at.AdvisorOff = config.AdvisorDisabled(w.tomlCfg)
	if w.loop != nil {
		at.PrefillProfiles = w.loop.PrefillProfiles()
	}
	// Draft-verify ladder (config `draft_verify`, tri-state, default OFF).
	// When on, a file-changing draft is sieved by verify_commands (free,
	// objective) and then judged by the COORDINATOR's model (the big one,
	// `provider`) on the diff + evidence. Nil/false = the task tool is
	// byte-identical to before. The verdict runs on the coordinator's
	// provider even when workers use task_model — that asymmetry (small
	// drafts, big verdict) is the whole point.
	at.VerifyCommands = w.tomlCfg.VerifyCommands
	if resolveDraftVerify(w.tomlCfg.DraftVerify) {
		at.DraftVerify = &agent.DraftVerifyConfig{
			Enabled:        true,
			VerifyCommands: w.tomlCfg.VerifyCommands,
			MaxRounds:      w.tomlCfg.DraftVerifyMaxRounds,
			Verdict:        w.provider,
		}
		log.Printf("draft-verify: ON · verify_commands=%v · max_rounds=%d · verdict=%s",
			w.tomlCfg.VerifyCommands, w.tomlCfg.DraftVerifyMaxRounds, w.provider.Name())
	}
	// Preflight repo context (config `preflight_repo`, tri-state, default
	// ON). When on, a compact repo-state block (hard token budget) is
	// appended ONCE to the first user message — the variable side of the
	// prompt, never the system prefix, so the KV-cache front stays stable
	// — and freshly rebuilt for every delegated worker's briefing (cold
	// contexts benefit most). Main-loop collection waits for an actual project
	// turn, so startup and greetings do not run Git or scan the repository.
	if resolvePreflightRepo(w.tomlCfg.PreflightRepo) {
		home := w.home
		w.loop.SetNextCoordinatorAddonSource(func(ctx context.Context) string {
			block := preflight.BuildContext(ctx, home, preflight.Options{Layout: true})
			if block != "" && ctx.Err() == nil {
				log.Printf("preflight: repo context ~%d tok (project turn)", preflight.EstimateTokens(block))
			}
			return block
		})
		at.PreflightContext = func(ctx context.Context) string {
			return preflight.BuildContext(ctx, home, preflight.Options{Layout: true})
		}
	}
	// F14: hide_messages binds to the loop (Hider + message count), so it
	// is registered here, after NewLoop, and stays opt-in (tool_search).
	hideTool := tools.NewHideMessages(w.loop, func() int {
		return len(w.loop.AllMessages())
	})
	provided := map[string]tools.Tool{"hide_messages": hideTool.Spec()}
	var rows []assembly.Entry
	if !w.delegationOff {
		provided["task"] = at.Spec()
		provided["send_message"] = agent.NewSendMessageToolFor(at).Spec()
		provided["task_stop"] = agent.NewTaskStopTool(at.Workers).Spec()
		provided["bench_slot"] = agent.BenchSlotTool{}.Spec()
		rows = append(assembly.Delegation(assembly.SurfaceTUI, w.coordinatorMode), assembly.Entry{Tool: "bench_slot"})
	}
	rows = append(rows, assembly.Entry{Tool: "hide_messages"})
	assembly.Register(w.registry, rows, &assembly.Deps{Checkpoint: w.checkpoint, Provided: provided})
	return at, nil
}
