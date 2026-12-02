package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"supercli/internal/agent/ultrawork"
	"supercli/internal/llm"
	"supercli/internal/llm/draft"
	"supercli/internal/tools"
)

// keepThinkingEnabled permits explicit legacy reasoning replay. By default
// display text stays in the UI/archive. Provider-native continuation state
// is preserved independently; this switch only controls the legacy text tail.
func keepThinkingEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SUPERCLI_KEEP_THINKING"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// newRunID returns a short opaque identifier for one agent loop. It
// only has to be unique among the runs sharing a tool_errors.log, so
// 8 random bytes is ample and no clock or counter is involved.
func newRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

// NewLoop returns a configured Loop. Provider and Registry are
// required; an error is returned if either is nil.
// DefaultMaxSteps is the step limit of one Run when nothing stricter is set:
// the internal crash-safety backstop (run_budget.go), never reached in normal
// work. There is no fixed work budget in steps: a run ends when its task is
// done, when it is stopped, or when the loop detectors (loop_reflect.go,
// loop_window.go) find it is not progressing. An explicit max_steps or
// task_max_steps is a user budget; reaching either pauses the run.
const DefaultMaxSteps = HardStepBackstop

func NewLoop(cfg LoopConfig) (*Loop, error) {
	if cfg.Provider == nil {
		return nil, fmt.Errorf("agent.NewLoop: provider is nil")
	}
	if cfg.Registry == nil {
		return nil, fmt.Errorf("agent.NewLoop: registry is nil")
	}
	if cfg.UserInstructionsForRun != nil && strings.TrimSpace(cfg.System) == "" {
		return nil, fmt.Errorf("agent.NewLoop: UserInstructionsForRun requires a non-empty System")
	}
	cfg.Registry.EnsureReadOutput()
	toolOutputsFollowWriter := cfg.ToolOutputs == nil
	if toolOutputsFollowWriter {
		cfg.ToolOutputs, _ = cfg.Writer.(tools.OutputPersistence)
	}
	if cfg.MaxSteps == 0 {
		cfg.MaxSteps = DefaultMaxSteps
	}
	system := systemWithUserInstructions(cfg.System, cfg.UserInstructions)
	msgs := make([]llm.Message, 0, len(cfg.InitialMessages)+4)
	if system != "" {
		msgs = append(msgs, llm.Message{Role: llm.RoleSystem, Content: system, Origin: &llm.ContextOrigin{Source: llm.SourceInstructions}})
	}

	loop := &Loop{
		provider:                 cfg.Provider,
		registry:                 cfg.Registry,
		caps:                     cfg.Caps,
		system:                   system,
		baseSystem:               cfg.System,
		projectInstructions:      cfg.ProjectInstructions,
		userInstructions:         strings.TrimSpace(cfg.UserInstructions),
		userInstructionsForRun:   cfg.UserInstructionsForRun,
		briefing:                 cfg.Briefing,
		liveContext:              strings.TrimSpace(cfg.LiveContext),
		liveContextForRun:        cfg.LiveContextForRun,
		liveContextBlocksForRun:  cfg.LiveContextBlocks,
		refreshContextWindow:     cfg.RefreshContextWindow,
		userDownloadsDir:         cfg.UserDownloadsDir,
		maxSteps:                 cfg.MaxSteps,
		thinTools:                cfg.ThinTools,
		stableToolset:            cfg.StableToolset,
		catalogHoist:             cfg.CatalogHoist,
		tailReplace:              cfg.ReplaceContextTail,
		orchestrator:             cfg.Orchestrator,
		taskParallel:             cfg.TaskParallel,
		taskParallelWarnLocal:    cfg.TaskParallelWarnLocal,
		thinHintMax:              cfg.ThinHintMax,
		baseDir:                  cfg.BaseDir,
		writer:                   cfg.Writer,
		imageStore:               cfg.ImageStore,
		toolOutputs:              cfg.ToolOutputs,
		toolOutputsFollowWriter:  toolOutputsFollowWriter,
		errorLog:                 cfg.ErrorLog,
		runID:                    newRunID(),
		reflector:                cfg.Reflector,
		reflectEvery:             cfg.ReflectEvery,
		adaptiveReflect:          cfg.AdaptiveReflection,
		patternInjector:          cfg.PatternInjector,
		creditTracker:            cfg.CreditTracker,
		modelID:                  llm.ProviderModelName(cfg.Provider),
		keepThinking:             cfg.KeepThinking || keepThinkingEnabled(),
		discardPreviousReasoning: llm.DiscardPreviousReasoning(),
		windowFor:                cfg.WindowFor,
		contextWindowFor:         cfg.ContextWindowFor,
		contextProvider:          cfg.ContextProvider,
		scopedWindowFor:          cfg.ScopedContextWindowFor,
		summarizer:               cfg.Summarizer,
		learnLimit:               cfg.LearnLimit,
		prefillProfiles:          cfg.PrefillProfiles,
		pruneProtect:             cfg.PruneProtectTokens,
		Messages:                 msgs,
		routeMap:                 DefaultRouteMap(),
		route:                    RouteCoordinator,
		navigate:                 cfg.EnableNavigator,
		skipImplementationHint:   cfg.SkipImplementationHint,
		navAuto:                  cfg.NavigatorAuto,
		navKeywordsOnly:          cfg.NavigatorKeywordsOnly,
		navProvider:              cfg.NavigatorProvider,
		// Phase telemetry rides the same recorder (and the same
		// default-on wiring) as the historical per-turn stats — it is
		// no longer gated on the F11 draft bridge being configured.
		stats:     cfg.Stats,
		reviewCfg: cfg.Review,
		completionCheck: cfg.CompletionCheck,
		nameCheck:       cfg.NameCheck,
		computeHintOn:   cfg.ComputeHint,
	}

	// GUI continuations enter through InitialMessages; TUI /resume uses
	// LoadConversation. Both must restore the same clean model history.
	loop.Messages = append(loop.Messages, loop.cleanModelHistory(cfg.InitialMessages)...)

	// F9 ultrawork wiring. We build the Sisyphus enforcer
	// once at construction time and Reset() it at the
	// start of every Run. The gates live in the Wiring
	// itself; we hold a pointer so the loop can call
	// CheckGates directly.
	if cfg.Ultrawork != nil {
		loop.ultraworkGates = cfg.Ultrawork
		loop.ultraworkSisyphus = &ultrawork.Sisyphus{
			Goal:           cfg.Ultrawork.Goal,
			MaxConsecutive: cfg.Ultrawork.SisyphusMax,
		}
	}

	// F11 draft wiring. We build the bridge once at
	// construction time; per-Run the policy's Drafted
	// set is reset. Both Draft and DraftProvider must
	// be non-nil for the bridge to be constructed —
	// half-configured F11 is treated as off.
	if cfg.Draft != nil && cfg.DraftProvider != nil {
		bridge, err := draft.NewBridge(cfg.Draft, cfg.DraftProvider)
		if err == nil {
			loop.draftBridge = bridge
			loop.draftPolicy = cfg.Draft
			loop.draftSavings = draft.NewSavings()
			loop.draftOverrideSink = cfg.DraftOverrideSink
		}
	}

	// F5.d: build the patterns section at session start
	// and append it as a system message. We do this
	// synchronously so the very first provider call sees
	// the patterns. A build error is logged but not fatal.
	if cfg.PatternInjector != nil {
		injection, err := cfg.PatternInjector.Build(context.Background(), system)
		if err == nil && injection != "" {
			patMsg := llm.Message{Role: llm.RoleSystem, Content: injection}
			loop.Messages = append(loop.Messages, patMsg)
			loop.persist(context.Background(), patMsg)
		}
	}
	if loop.hasSessionImages() {
		loop.enableSessionImageTool()
	}
	return loop, nil
}
