package app

import (
	"supercli/internal/account/codexauth"
	"supercli/internal/assembly"
	"supercli/internal/llm/prompt"
	"supercli/internal/storage/goal"
	"supercli/internal/system/config"
	"supercli/internal/system/uilang"
)

// codexAuthMgr handles ChatGPT-subscription (Codex) OAuth tokens.
// Set once at startup from the [codex_auth] config section;
// buildProvider and the /login and /logout commands use it.
var codexAuthMgr *codexauth.Manager

// initCodexAuth builds the codex auth manager from config.
func initCodexAuth(dataDir string, t config.TomlConfig) {
	codexAuthMgr = codexauth.NewManager(dataDir, codexauth.Options{
		ClientID:   t.CodexAuth.ClientID,
		Issuer:     t.CodexAuth.Issuer,
		BackendURL: t.CodexAuth.BackendURL,
		Language:   uilang.Resolve(t.Language),
	})
}

// supercliSystemPromptBase is the layered system prompt
// shared by the main loop and any F6 Darwin children. It
// defaults to core + extended guidance; main() rebuilds it
// once the model's tier is known — small-tier models get the
// core only (see internal/prompt and internal/tier).
var supercliSystemPromptBase = prompt.Build(false)
var supercliModelProfile string
var supercliUserInstructions string
var supercliProjectInstructions string
var supercliCoordinatorMode bool

// supercliOrchestratorMode is the HARD delegation mode (explicit
// `orchestrator = true`). When true the main loop runs with a
// restricted registry (agent.OrchestratorRegistry): delegation + a
// read-only lookup set only, so the coordinator physically cannot edit
// files or run commands and must delegate via `task`. Resolved once in
// main() from config; /orchestrator persists the change for next launch.
var supercliOrchestratorMode bool

// supercliDelegationDisabled is the explicit `orchestrator = false` state.
// Unlike the nil/default adaptive state, it removes task/send_message/task_stop
// from the main agent entirely, so "never" is a real capability boundary and
// not merely a prompt suggestion.
var supercliDelegationDisabled bool

// memoryBriefing is the code-built session-start briefing (user
// preferences, project card, recent session summaries, other
// projects). Set once in main() before the loop is created.
var memoryBriefing string

// workingDirNote states the ACTUAL sandbox root (the BaseDir the
// file tools enforce) so the model uses the right path on its
// first file call. Derived in main() from the same resolved home
// the tools get — never hardcoded. It rides the per-run live context
// (request tail), after the briefing, so it wins over any conflicting
// project path a memory fact might mention and does not split the
// cacheable system prefix between projects.
var workingDirNote string

// buildSystemPrompt returns the base prompt plus the
// current ISO date stamp and, if a goal service is
// passed and has an active goal, the [current_goal]
// block listing the title and pending tasks.
//
// F8: goal injection lives here so the main agent and
// any Darwin children see the same active goal.
func buildSystemPrompt(svc *goal.Service) string {
	return buildSystemPromptWithInstructions(svc, supercliUserInstructions)
}

func buildSystemPromptWithInstructions(svc *goal.Service, instructions string) string {
	return buildSystemPromptLayers(svc, instructions, true)
}

func buildSystemPromptLayers(svc *goal.Service, instructions string, includeMemory bool) string {
	// No date here: a date in the stable prefix changes it every day; the
	// request tail carries the current local date and time. The TUI keeps
	// the staleness guidance and OS hint in the prefix (batch: OS hint only;
	// web: neither).
	spec := assembly.PromptSpec{
		Base:          supercliSystemPromptBase,
		Platform:      assembly.PlatformWithStaleness,
		ModelProfile:  supercliModelProfile,
		Project:       supercliProjectInstructions,
		User:          instructions,
		Goals:         svc,
		LogGoalErrors: true,
	}
	// Orchestrator mode is a stricter coordinator: its lean preamble
	// replaces the coordinator section (it subsumes the delegate-first
	// guidance and adds the hard "you have no edit/run tools" boundary).
	if supercliOrchestratorMode {
		spec.Role = assembly.RoleOrchestrator
	} else if supercliCoordinatorMode {
		spec.Role = assembly.RoleCoordinator
	}
	if !supercliMemoryAtStartup {
		// Memory off for this session: no memory hint, briefing or memory
		// tool guidance in the frozen prefix (remember/recall are not
		// registered), only a short note so the model does not promise to
		// remember. The memory-on prompt below stays byte-identical.
		spec.Base = prompt.WithoutMemoryHints(spec.Base)
		spec.SurfaceLayers = append(spec.SurfaceLayers, prompt.MemoryOffGuidance)
		return assembly.BuildSystemPrompt(spec)
	}
	if includeMemory {
		spec.SurfaceLayers = append(spec.SurfaceLayers, memoryBriefing)
	}
	spec.SurfaceLayers = append(spec.SurfaceLayers, prompt.MemoryGuidance(true))
	return assembly.BuildSystemPrompt(spec)
}
