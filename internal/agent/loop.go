package agent

import (
	"context"
	"fmt"
	"strings"
	"supercli/internal/system/bgcmd"
	"sync"
	"sync/atomic"
	"time"

	"supercli/internal/agent/ultrawork"
	"supercli/internal/llm"
	"supercli/internal/llm/draft"
	"supercli/internal/maintenance"
	"supercli/internal/system/stats"
	"supercli/internal/tools"
)

// SessionWriter is the minimal contract the loop needs to
// persist messages as they are produced. It is implemented by
// session.Store in F2.c. The interface lives here so that the
// agent package does not depend on the session package.
type SessionWriter interface {
	// AppendMessage is called exactly once per message the
	// loop adds to l.Messages. Implementations must be safe
	// for concurrent use.
	AppendMessage(ctx context.Context, msg llm.Message) error
	// UpdateUsage is called once per turn with the cumulative
	// tokens spent in that turn. (F2.c uses additive
	// accumulation.)
	UpdateUsage(in, out int) error
}

// usageContextWriter lets production writes obey cancellation and deadlines.
type usageContextWriter interface {
	UpdateUsageContext(context.Context, int, int) error
}

// interruptedUsageWriter avoids SQLite lock waits when ending a canceled stream.
type interruptedUsageWriter interface {
	TryUpdateUsage(context.Context, int, int) error
}

// contextProjectionWriter is an optional extension implemented by the
// SQLite session writer. It stores the exact provider-visible view while
// the ordinary writer retains the full transcript.
type contextProjectionWriter interface {
	SaveContextProjection(ctx context.Context, msgs []llm.Message) error
}

// imageExternalizer is an optional extension implemented by durable session
// writers. Tool images are moved out of message memory before they enter
// history; the returned ImageRef points at the durable file and contains no
// inline base64 payload.
type imageExternalizer interface {
	ExternalizeImage(ctx context.Context, mediaType string, data []byte) (llm.ImageRef, error)
}

// SessionReader is the resume contract. F2.c reads the
// conversation history back as []llm.Message.
type SessionReader interface {
	ReadMessages(ctx context.Context) ([]llm.Message, error)
}

// Loop is the production Agent. It streams model output, executes
// tool calls, feeds the results back, and repeats until the model
// emits a "stop" finish reason or MaxSteps is hit.
type Loop struct {
	sessionBusy atomic.Bool
	// Background wake-up (background_wake.go): reports appended after the
	// model's latest request, running detached workers and the host scheduler.
	unseenNotices atomic.Int32
	// unseenReports names those reports (background_unseen.go); carriedReports
	// are a previous loop's unseen reports handed to this run by the host.
	unseenReports    unseenReportList
	carriedReportsMu sync.Mutex
	carriedReports   []WorkerReportRef
	backgroundActive atomic.Int32
	// conversationWorkers: the host's count of the conversation's running
	// workers across runs (coordinator_command_cap.go); guarded by wakeMu.
	conversationWorkers func() int
	wakeMu              sync.Mutex
	wake                *WakeScheduler
	wakeTurn            bool // current Run is an automatic wake-up (owner-only)
	// wakeProgress counts effectful tool calls of the current Run (workers
	// started/resumed, file changes, commands, goal updates). An automatic
	// turn with none counts against the wake-up cap (WakeScheduler).
	wakeProgress       atomic.Int32
	conversationEpoch  atomic.Uint64
	backgroundMu       sync.Mutex
	backgroundPending  atomic.Bool
	backgroundMessages []backgroundMessage
	// idleDelivery is closed when a report saved while idle releases the
	// conversation; nil while no idle delivery owns it (backgroundMu).
	idleDelivery chan struct{}
	// speculative is the single in-flight background compaction summary.
	speculativeMu sync.Mutex
	speculative   *speculativeCompact
	// rejectedCompact is the last older prefix whose summary was not smaller.
	rejectedCompact      []llm.Message
	rejectedCompactEpoch uint64

	provider                llm.Provider
	registry                *tools.Registry
	toolDefsSnapshot        toolDefinitionSnapshot
	requestedContextCache   requestedToolContextSnapshot
	caps                    *llm.CapabilityRegistry
	system                  string
	baseSystem              string
	projectInstructions     string
	userInstructions        string
	userInstructionsForRun  func(context.Context) (string, error)
	briefing                string
	liveContext             string
	liveContextForRun       func(context.Context) (string, error)
	liveContextBlocks       []llm.ContextBlock
	liveContextBlocksForRun func(context.Context) ([]llm.ContextBlock, error)
	liveContextDirty        bool
	liveContextEpoch        uint64
	pendingContextUsage     llm.ContextUsage
	pendingContextEpoch     uint64
	// Set by the actual preceding continuation boundary, never inferred from
	// report text or the mere presence of tool results in retained history.
	nextCallReason         llm.CallReason
	refreshContextWindow   func(context.Context) error
	userDownloadsDir       func() (string, error)
	downloadExportContext  string
	downloadHumanContext   []downloadRequestContext
	downloadHistoryLoaded  bool
	downloadHistorySession string
	maxSteps               int
	thinTools              bool
	stableToolset          bool
	catalogHoist           bool
	orchestrator           bool
	// taskParallel decides whether a batch of multiple `task` calls in
	// one model turn runs concurrently. Resolved by the app layer:
	// parallel for cloud backends, sequential for local ones (one GPU
	// slot serializes them anyway and interleaved contexts thrash the
	// KV cache), with a config override. taskParallelWarnLocal is set
	// when the resolution is "parallel on a local backend" (forced) so
	// the loop can warn once at execution time. taskParallelWarned
	// guards that one-shot warning.
	taskParallel          bool
	taskParallelWarnLocal bool
	taskParallelWarned    bool
	thinHintMax           int
	// hoistedPre freezes the thin-tools preamble bytes for the whole
	// session when stableToolset is on: the preamble then lives in the
	// stable system prefix (paid once, KV-cached) instead of being
	// re-injected — and re-evaluated by llama.cpp — behind the growing
	// history every step. hoistedPreSet gates the lazy first render so
	// the freeze happens after any SetRegistry swap. Guarded by nothing:
	// providerMessages runs on the loop goroutine only.
	hoistedPre    string
	hoistedPreSet bool
	tailReplace   bool
	tailPin       *tailPin
	baseDir       string
	writer        SessionWriter
	// imageStore saves tool images when there is no conversation writer
	// (workers): media files only, never transcript messages.
	imageStore            imageExternalizer
	hostPower             hostPowerState
	invocationPersistence invocationPersistence
	toolOutputs           tools.OutputPersistence
	// autoResumeStore keeps the conversation's automatic-resume grant
	// (auto_resume.go); nil = never granted.
	autoResumeStore AutoResumeStore
	// Derived stores follow session changes; explicit worker/embedder stores do not.
	toolOutputsFollowWriter bool
	// persistHealth tracks session-write reliability: sticky
	// first error, failure counter, in-order retry buffer and
	// the one-shot UI warning. See persist_health.go.
	persistHealth persistHealth
	errorLog      ErrorLogger
	// runID labels every tool_errors.log record this loop writes so
	// failures can be grouped back into the run that produced them.
	// curStep is the step index the loop is currently executing; it
	// orders those records within the run. Written by the loop
	// goroutine, read by tool goroutines during parallel dispatch.
	runID            string
	curStep          atomic.Int64
	reflector        Reflector
	reflectEvery     int
	adaptiveReflect  bool
	patternInjector  PatternInjector
	creditTracker    CreditTracker
	modelID          string
	contextModel     contextModelState
	toolDiscovery    toolDiscoveryState
	workflowTools    []string
	workflowRevision uint64
	resultReuse      toolResultReuse
	completedOps     completedOperations
	nativeReads      []llm.ToolDef // immutable, bounded read contracts selected once per registry
	nativeReadsSet   bool
	nativeRunTools   []llm.ToolDef // initially requested contracts, stable within one Run
	nativeRunSet     bool
	// Only requested screen-capture turns carry this optional tool's schema.
	screenshotForRun   bool
	headlessForRun     bool
	downloadForRun     bool
	downloadPageForRun bool
	// webForRun: the prompt names a public web source (a URL, "online",
	// "internet", a site) or asks for news/latest facts. web_lookup is not in
	// the thin core, so such a turn carries its contract in the request tail
	// (and web_fetch for a URL) instead of needing a tool_search round.
	webForRun    bool
	webURLForRun bool

	// Optional legacy reasoning replay (SUPERCLI_KEEP_THINKING, default off).
	// Assistant reasoning is stripped before entering Messages, while the
	// full stream remains persisted for the UI. Explicit opt-in retains a
	// separate block for the request tail; /clear and session loads reset it.
	// Snapshot at the start of Run so a UI change cannot alter an active turn.
	discardPreviousReasoning bool
	keepThinking             bool
	lastThinking             string
	// Complete native blocks from the current response, persisted separately
	// from the reasoning text rendered by GUI/TUI.
	nativeReasoning []*llm.ReasoningBlock

	// sessUsage accumulates provider-reported token usage across
	// every Run of this loop (the whole TUI session). Guarded by
	// sessUsageMu because /context reads it from the TUI goroutine.
	sessUsage   Usage
	sessUsageMu sync.Mutex

	// lastTurn* hold the provider-reported accounting for the most
	// recent turn (not cumulative), for the status-line cache-hit% and
	// reasoning-token badges. Guarded by sessUsageMu. lastTurnSet flips
	// true after the first turn that carried provider usage.
	lastTurnPrompt    int
	lastTurnCached    int
	lastTurnOutput    int
	lastTurnReasoning int
	lastTurnSet       bool
	// contextBase* calibrate the cheap next-request estimate with the most
	// recent provider-reported prompt usage. The calibration is additive only
	// while the estimated request grows; if history is compacted/pruned/hidden
	// and the estimate shrinks, window.go deliberately falls back to the raw
	// estimate until the provider supplies a fresh baseline.
	contextBaseExact int
	// serverTruncated is set when the provider reported a shortened prompt
	// (silent n_ctx truncation); the next step repairs it like a rejection.
	serverTruncated      bool
	contextBaseEstimated int
	contextBaseRoute     RouteMode

	// Auto-compact wiring (wave 4). windowFor resolves the
	// model's context window (config > provider metadata >
	// learned > default); summarizer produces the /compact
	// summary; learnLimit persists a limit discovered from a
	// provider context-length error.
	windowFor        func(model string) int
	contextWindowFor func(model string) ContextWindowResolution
	contextProvider  string
	scopedWindowFor  func(provider, model string) ContextWindowResolution
	summarizer       Summarizer
	learnLimit       func(model string, limit int)
	// prefillProfiles learns a latency budget from measured prompt size,
	// reported cache reuse and TTFT. It is scoped by contextProvider+model and
	// deliberately independent of whether the endpoint looks local or remote.
	prefillProfiles *llm.PrefillProfiles
	// lastCallTTFT is measured by consume from stream handoff to the first
	// model output (including buffered tool progress). Single-owner while running.
	lastCallTTFT             time.Duration
	lastCallGeneration       time.Duration
	lastCallOutputFrames     int
	lastCallReasoningStarted bool
	generationIncomplete     bool
	generationTokens         int
	generationDuration       time.Duration
	// pruneProtect: tool-result tokens protected from pruning
	// (prune.go). 0 = defaultPruneProtectTokens, negative = prune
	// disabled.
	pruneProtect int
	// pruneRefusedEst memoizes the request estimate at which the last
	// prune scan decided nothing was worth reclaiming. While the
	// estimate stays within pruneRecheckGrowFrac of it, the O(history)
	// scan is skipped — the verdict cannot change without growth.
	// 0 = no memo (first scan, or the last scan actually pruned).
	// Run-goroutine only, like the rest of the prune path.
	pruneRefusedEst int

	// F9 ultrawork wiring. When non-nil, the loop:
	//   - detects the "ultrawork"/"ulw" keyword in the user
	//     prompt and (if the gates pass) flips ultraworkMode
	//     to true and injects the ultrawork system-prompt
	//     section
	//   - runs the Sisyphus enforcer at the end of every
	//     turn; when it returns (true, reminder) the loop
	//     re-prompts the model instead of emitting DoneEvent
	ultraworkGates    *ultrawork.Wiring
	ultraworkSisyphus *ultrawork.Sisyphus
	ultraworkMode     bool
	ultraworkReminder string // latest continuation, scoped to this Run

	// F11 draft wiring. The bridge calls a cheap
	// "draft" model before each verifier call when
	// the policy says so; the draft's plan is
	// injected as a system message so the verifier
	// sees it. bridge is non-nil only when both
	// cfg.Draft is non-nil and cfg.DraftProvider
	// is non-nil.
	draftBridge  *draft.Bridge
	draftPolicy  *draft.Policy
	draftSavings *draft.Savings
	// Per-step tool names we are about to invoke
	// (used to decide CriticalOnly drafts before
	// the actual tool execution). Populated per
	// iteration from the verifier's toolCalls slice.
	upcomingTools []string
	// invoke_tool dispatch counters. A resolved envelope is rewritten to
	// its target before anything is recorded, so successes leave no trace
	// while failures do — the dispatcher's hit rate was unmeasurable.
	// invokeDispatchStep is the current step's count (loop goroutine only,
	// reset per step); invokeDispatchTotal is the session total and is read
	// from outside the loop goroutine.
	invokeDispatchStep  int
	invokeDispatchTotal atomic.Int64
	// Last draft plan we injected, kept so we can
	// compare to the verifier's first text response
	// to compute savings / detect overrides.
	lastDraftText     string
	lastDraftTokens   int
	draftOverrideSink DraftOverrideSink
	stats             stats.Recorder
	// toolEvidence is reset for each user Run. A model-issued positive goal
	// verification must follow at least one successful, concrete tool result in
	// that same foreground run; manual UI verification bypasses the agent loop.
	toolEvidence atomic.Bool
	// concreteFailure is true when the latest concrete tool result failed. Goal
	// task completion and passing verification are held back until the model
	// performs another successful concrete action. This prevents a red test or
	// failed write from being immediately declared complete.
	concreteFailure atomic.Bool
	failedChecks    failedChecks
	// Per-invocation worker evidence sink; no prompts, history or environment values.
	verificationObserver func(verificationObservation)
	// stepUsageObserver, when set, gets this Run's token usage and model
	// turns after every step, so a running worker shows live counters.
	stepUsageObserver func(total Usage, steps int)

	// stepPhaseWall accumulates the DISJOINT wall-clock phases of the
	// current step (context_prepare, request_encode, backend_wait,
	// stream_total, tool_execution) so statsEndStep can attribute the
	// remainder of the step to next_turn_prepare. Loop-goroutine only —
	// overlapping phases recorded from worker goroutines (per-tool
	// timings, session_persist) go straight to the recorder and are
	// deliberately kept out of this sum, otherwise the remainder would
	// double-count and go negative. Reset at every statsStartStep.
	stepPhaseWall time.Duration
	// stepAuxWall accumulates the wall time of model-powered AUX
	// operations inside the current step (draft, auto-compact
	// summary, reflection). Each is recorded as its own
	// "model:<purpose>" phase and added to stepPhaseWall, so
	// context_prepare and next_turn_prepare keep measuring PURE
	// CLI overhead — hidden inference no longer inflates them.
	// Loop-goroutine only; reset at every statsStartStep.
	stepAuxWall time.Duration
	// statsStepOpen tracks whether a telemetry turn is currently
	// open, so helper inference that runs BETWEEN steps (the
	// navigator classifies the route before step 1 exists) is not
	// silently dropped. pendingAux* buffer those calls until
	// statsStartStep books them onto the turn they delayed.
	// Loop-goroutine only.
	statsStepOpen   bool
	pendingAuxCalls int
	pendingAuxWall  time.Duration
	// Owner-goroutine counters wait for the next stats step, not a new model call.
	pendingWorkerContext      stats.WorkerContext
	pendingWorkerContextEpoch uint64

	// F14 selective context deletion. The hidden
	// shadow slice has the same length as Messages;
	// a true entry means the corresponding message
	// is replaced by a placeholder in the provider's
	// view (VisibleMessages) but remains in Messages
	// (and remains persisted + searchable via F13).
	// Reset on Run start.
	hidden []bool
	// pinnedTask is a worker's original brief, sent as a leading system
	// block with every request (request-only: never stored, compacted or
	// elided). See worker_brief.go.
	pinnedTask string
	// lastCompactNote is the state note of the latest compaction (UI only).
	lastCompactNote string

	// extOut is an optional channel for events
	// that don't belong to a single Run (F12
	// ConsultEvent from a /council slash command
	// or a consult tool call). Set by main.go via
	// SetExternalSink; never closed by the loop.
	// Emit is non-blocking.
	// Atomic: detached background workers Emit after their run ended while
	// a host re-points the sink (GUI per-session pump).
	extOut atomic.Pointer[chan<- Event]
	// reportHandoff routes late worker reports to the conversation's running loop.
	reportHandoff reportHandoff

	// routeMap selects a cheap per-run provider view. Chat-only mode removes
	// tool schemas and the full coordinator prompt for simple conversation.
	routeMap RouteMap
	route    RouteMode
	navigate bool
	// Role policy: analysis workers must not be instructed to implement edits.
	skipImplementationHint   bool
	implementationHintForRun string
	// statusOnlyForRun marks a user turn that only asks how the work is
	// going (or is small talk): it gets the worker states as a hint and no
	// completion check; no call is refused for it (see status_turn.go).
	statusOnlyForRun bool
	// alert is the last watchdog or loop alert of this Loop's run
	// (auto_stop.go).
	alert workerAlert
	// wakeTurnForRun marks an automatic wake-up turn (no user message): it
	// reports worker results but never resumes a failed or stopped worker.
	wakeTurnForRun bool
	// userPromptForRun is this turn's raw user message ("" in a wake turn).
	userPromptForRun string
	// runMutations counts successful, non-inert file mutations of the
	// current run (a worker's "done" with none of them needs review).
	runMutations atomic.Int64
	// loopWin is the relative-window loop detector (loop_window.go).
	loopWin loopWindow
	// workerStatusSource lists this conversation's workers for a status
	// turn. Bound by NewAgentTool; nil without delegation.
	workerStatusSource func() []Snapshot
	// workerStatusLookup finds a worker the live registry does not hold
	// (saved before a restart). Bound by NewAgentTool.
	// Returns the status and the last error ("" when unknown).
	workerStatusLookup func(context.Context, string) (string, string)
	// navAuto (only meaningful with navigate) makes routing keyword-first:
	// a confident RouteMap hit skips the extra navigator model round-trip;
	// only ambiguous prompts fall back to the model navigator.
	navAuto bool
	// navKeywordsOnly uses the safe coordinator fallback for ambiguous
	// prompts instead of spending an extra call on the main model.
	navKeywordsOnly bool
	// navProvider (optional) runs the navigator's route classification
	// on a small side provider instead of the main one. On a llama.cpp
	// host with a single slot the navigator prompt (different prefix)
	// evicts the coordinator's KV cache, forcing a full prefill re-eval
	// on the next call — routing it to another model/host avoids that.
	// nil = classify on the main provider (historical behaviour). Any
	// error still degrades to the keyword RouteMap fallback.
	navProvider llm.Provider

	// nextUserAddon is appended ONCE to the next Run's user message
	// (then cleared). Used by the preflight repo-context block
	// (config preflight_repo): the block rides the VARIABLE side of
	// the prompt — a user message — never the system prefix, so the
	// stable KV-cache front is untouched. Set via SetNextUserAddon.
	nextUserAddon string
	// nextUserImages are delivered directly with the next user message. They
	// remain available across all provider/tool steps of that Run, then their
	// heavy base64 payload is removed before a later Run can reuse it.
	nextUserImages []llm.ImageRef
	// nextCoordinatorAddon is the route-aware variant used by repository
	// preflight. It waits until a coordinator turn, so greetings and general
	// advice do not pay hundreds of irrelevant repository tokens. Unlike the
	// user's actual message it is absent from the raw transcript (the model
	// projection may retain it for continuation).
	nextCoordinatorAddon string
	// The source defers filesystem work until this context actually needs it.
	nextCoordinatorAddonSource func(context.Context) string

	// interjections are user messages typed while a Run is active. The TUI
	// enqueues from Bubble Tea's goroutine; the loop drains only between model
	// steps, so history mutation remains single-owner and tool-call/result pairs
	// can never be split. The small cap prevents an unattended UI from growing
	// an unbounded side queue.
	interjectionMu    sync.Mutex
	interjections     []pendingInterjection
	interjectionsOpen bool
	interjectionCtx   context.Context
	interjectionSeq   uint64

	// chatWindowStart is the sticky start (a VisibleMessages index) of
	// the growing history window used by the light routes (chat-only /
	// advisor / clarify). It only ever moves FORWARD, in one big jump,
	// when the window outgrows chatWindowMaxTokens — so between jumps
	// each light-route request is a strict append to the previous one
	// and the provider-side KV prompt cache gets full prefix hits.
	// Reset to 0 whenever the conversation body is rebuilt
	// (LoadConversation, CompactWithSummary).
	chatWindowStart int

	// identicalFails blocks a third identical failed tool call in a Run.
	identicalFails identicalFailureGate

	// verifyTrail records the last verification command of a Run for the
	// non-blocking claim check on the final answer.
	verifyTrail verificationTrail

	// checkCycles notices edits that return to versions already shown to
	// fail the same check, and stops such a loop after a few repeats.
	checkCycles checkCycles
	// deadEnd ends a worker run whose file changes keep failing the same way.
	deadEnd deadEndTracker

	// identicalWrites blocks an identical successful mutation that has
	// already been applied repeatedMutationLimit times in a Run.
	identicalWrites identicalSuccessGate

	// emptyReplyNudges counts forced "answer the user after tools" retries.
	// A small bounded retry handles providers that need one extra turn without
	// ever allowing an empty post-tool response to masquerade as Done.
	emptyReplyNudges int
	// lastReplyCutOff: the latest reply ended at the output limit without
	// tool calls; cutOffContinues counts the automatic "continue" requests
	// that followed (per Run).
	lastReplyCutOff bool
	cutOffContinues int
	// runawayRetries counts per-Run re-requests after a tool call whose
	// arguments degenerated (whitespace, repeating block, size or time cap;
	// loop_runaway_retry.go).
	runawayRetries int
	// discardedUsage accumulates the usage of model calls of the current
	// step that were retried (dropped stream, runaway call, context retry),
	// so their tokens are still counted (loop_usage.go).
	discardedUsage *llm.Usage
	// completion is the per-Run completion-check state; completionCheck
	// is LoopConfig.CompletionCheck.
	completion      completionCheckState
	completionCheck bool
	// nameCheck is LoopConfig.NameCheck (loop_name_check.go).
	nameCheck bool
	// computeHintOn is LoopConfig.ComputeHint (compute_hint.go).
	computeHintOn bool

	// reviewCfg is the optional interactive post-work review (config
	// review_model); nil = off. postReview is its per-Run state.
	reviewCfg  *PostReviewConfig
	postReview postReviewState

	// finalReplyOnly is a one-step, model-independent guard used after a
	// complete standalone document mutation. The next provider request carries
	// no tool schemas and may only turn the successful result into a short
	// user-facing answer. This prevents both small models and over-eager large
	// models from recreating, rereading, or re-rendering an already finished
	// Word file. finalReplyFallback is used only for a provider that still emits
	// an empty response or an unsolicited tool call without schemas.
	finalReplyOnly     bool
	finalReplyFallback string

	// Messages is the running conversation. The loop appends to
	// it on every turn so the model sees the full history.
	Messages []llm.Message
	// visibleEstimate caches the exact estimate of the append-only,
	// fully-visible prefix. Most sessions never hide messages, so each
	// step prices only the newly appended tail instead of rescanning the
	// entire conversation. Rewrites explicitly invalidate the cache.
	visibleEstimateCount  int
	visibleEstimateTokens int
	// Source loop evidence must not survive removal from the provider context.
	sourceEvidenceEpoch uint64
	// sleepPollSteps counts steps in a row that only slept (sleep_polling.go).
	sleepPollSteps int
	// toolGate, when set (worker runs), runs before each tool call and may
	// hold it (the bench slot queue, bench_slot.go); the returned func ends
	// the call's hold.
	toolGate func(ctx context.Context, tc llm.ToolCall, out chan<- Event) (func(), error)
}

// chatWindowMaxTokens is the estimated-token threshold of the light-route
// history window. Light routes are cheap smalltalk prompts, so the window
// is kept small; but cutting it must be RARE and BIG — a per-turn trim
// would make the prompt non-append-only and cap KV-cache reuse by
// construction. chars/4 estimate, history only (the current turn is
// always sent in full).
const chatWindowMaxTokens = 3000

// chatWindowKeepMsgs is how many eligible messages survive a window jump.
const chatWindowKeepMsgs = 4

// chatWindowEligible mirrors the historical light-route tail filter:
// only plain user/assistant text — no system messages, no background
// task notifications, no tool-call turns — may leak into smalltalk.
func chatWindowEligible(m llm.Message) bool {
	if len(m.ToolCalls) > 0 {
		return false
	}
	if m.Role == llm.RoleUser {
		return isConversationUserTurn(m)
	}
	return m.Role == llm.RoleAssistant
}

// Reflector is the F5.a hook the loop calls every ReflectEvery
// steps. It returns the reflection text that will be appended
// to Messages as a system message before the next model call.
// Returning ("", nil) is a valid no-op.
//
// The interface lives in the agent package (not reflect) so
// the agent package does not depend on the reflect package.
// main.go wires the concrete reflect.ModelReflector.
type Reflector interface {
	Reflect(ctx context.Context, history []llm.Message) (string, error)
}

// PatternInjector is the F5.d hook. Build returns text to
// append to the system message at session start. Empty
// result is a no-op.
type PatternInjector interface {
	Build(ctx context.Context, systemContext string) (string, error)
}

// ErrorLogger is the F4.d hook the loop uses to record
// classified tool errors. It is satisfied by
// tools.ErrorLog; we keep the interface here to avoid a
// direct dependency from agent → tools.ErrorLog (test
// stubs can pass a no-op).
type ErrorLogger interface {
	Append(r tools.ErrorRecord)
}

// LoopConfig is the constructor input.
type LoopConfig struct {
	Provider llm.Provider
	Registry *tools.Registry
	// Caps, when non-nil, is used by the loop to decide if a
	// produced image needs to be re-encoded or dropped. When nil,
	// vision is assumed (matches what the provider was configured
	// with).
	Caps *llm.CapabilityRegistry
	// System is the system prompt prepended on every run. Empty
	// is fine.
	System string
	// ProjectInstructions is the repository policy already included in System.
	// Workers receive this scoped layer without the coordinator's private prompt.
	ProjectInstructions string
	// UserInstructions is the initial optional preference block, separate from
	// System so light conversation routes retain it without the coordinator prompt.
	UserInstructions string
	// UserInstructionsForRun refreshes that block once per user run under the
	// conversation lease. Empty means disabled. Workers use the owning run's
	// snapshot rather than reading application settings independently.
	UserInstructionsForRun func(context.Context) (string, error)
	// SkipImplementationHint omits the automatic implementation contract.
	// Read-only workers opt in; ordinary coordinator/implementation loops keep it.
	SkipImplementationHint bool
	// Briefing is the code-built memory briefing (user preferences,
	// project card, recent sessions). The coordinator route already
	// sees it inside System; chat/advisor routes replace System with
	// a minimal prompt, so the loop re-appends Briefing there — the
	// model must know durable user facts even in smalltalk.
	Briefing string
	// LiveContext holds current snapshots (memory, indexes) rebuilt between
	// turns. It is sent once at the request tail on every route, never inserted
	// into the stable system prefix or accumulated in persisted history.
	LiveContext string
	// LiveContextForRun refreshes transient context once before each user run,
	// keeping it out of persisted history and the stable system prefix.
	LiveContextForRun func(context.Context) (string, error)
	// LiveContextBlocks supplies source-labelled request-only snapshots. The loop
	// replaces them at run boundaries and after memory/goal/delegation mutations,
	// never while a provider owns its frozen request or between tool results.
	LiveContextBlocks func(context.Context) ([]llm.ContextBlock, error)
	// RefreshContextWindow reads optional runtime metadata once before a user
	// run, before compaction or the first model call. Workers leave it nil.
	// Applications should tolerate unavailable discovery and return an error
	// only when the user operation itself has been canceled.
	RefreshContextWindow func(context.Context) error
	// UserDownloadsDir enables explicit Downloads exports on human-facing loops.
	// Workers leave it nil: generated task text must never grant filesystem access.
	// A worker can still inherit a grant from its parent's authorized run context.
	UserDownloadsDir func() (string, error)
	// MaxSteps is how many model calls one Run may make. Zero means
	// DefaultMaxSteps, the internal crash-safety backstop that normal work
	// never reaches; a positive value is a user budget. Reaching either
	// pauses the run (BudgetError), it is not a failure. Negative means no
	// limit at all (dangerous).
	MaxSteps int
	// InitialMessages seeds the conversation. Used for tests and
	// for resuming a session. The session writer, if any, is
	// NOT called for these.
	InitialMessages []llm.Message
	// KeepThinking opts into replaying the previous assistant reasoning in
	// the request tail. Default false: reasoning remains UI/archive-only.
	// SUPERCLI_KEEP_THINKING=1 can also explicitly enable this legacy mode.
	KeepThinking bool
	// EnableNavigator turns on the cheap pre-request model router that chooses
	// chat/advisor/coordinator. Main SuperCli enables it; child workers and most
	// tests leave it off to avoid extra provider calls.
	EnableNavigator bool
	// NavigatorAuto (only meaningful with EnableNavigator) makes routing
	// keyword-first: a confident RouteMap classification is used directly,
	// and only ambiguous prompts pay for the navigator model round-trip.
	// Off = the navigator model runs every user turn (historical behaviour).
	NavigatorAuto bool
	// NavigatorKeywordsOnly (with NavigatorAuto) never calls a model merely
	// to select a route. Ambiguous prompts safely use coordinator mode.
	NavigatorKeywordsOnly bool
	// ThinTools enables the thin tool protocol on the coordinator
	// route: only thinCoreTools carry a full JSON Schema each turn;
	// the rest are advertised in a compact name+hint catalog and
	// pulled in on demand via tool_search. Default false preserves
	// the historical behaviour (every visible tool, full schema).
	// Intended for small/local models where schema bulk dominates
	// the prefill cost.
	ThinTools bool
	// StableToolset (only meaningful with ThinTools) keeps the
	// request `tools` list fixed for the whole session: a tool
	// activated via tool_search is NOT promoted into the
	// schema-carrying set. Its schema still reaches the model as
	// the tool_search result text (cache-safe, end of history) and
	// Registry.Execute runs it by name regardless of promotion.
	// Chat templates serialize `tools` at the very start of the
	// prompt, so keeping the list stable preserves the server-side
	// KV prompt cache across activations instead of invalidating
	// it on every tool load. Default false = historical behaviour
	// (activated tools get promoted, tools list grows).
	StableToolset bool
	// CatalogHoist (only meaningful with ThinTools+StableToolset)
	// moves the thin-tools preamble (sentinel instruction + dormant
	// catalog) from its per-request tail position into the stable
	// system prefix. At the tail its position shifts every step as
	// history grows, so llama.cpp re-evaluates the whole catalog
	// (hundreds–1500 tok) on every model call; hoisted, it sits in
	// the KV-cached prefix and is paid once per session. The rendered
	// bytes are frozen on first use so the prefix stays byte-stable.
	// Default false: the catalog keeps its recency placement until
	// the hoist is live-verified (risk: a small model may reach for
	// tool_search less reliably when the catalog is not at the end).
	CatalogHoist bool
	// ReplaceContextTail restores the legacy request-only tail that is
	// rebuilt at the end of every request. Default false: the tail is
	// pinned where it was first sent so requests stay append-only (see
	// loop_tail_pins.go).
	ReplaceContextTail bool
	// Orchestrator enables the HARD delegation mode. It does not by
	// itself restrict the registry (the app layer passes a restricted
	// registry via OrchestratorRegistry); it only tells the loop to
	// treat `task` as a schema-carrying thin-core tool so delegation is
	// directly callable with a full schema from turn 1. Default false.
	Orchestrator bool
	// TaskParallel makes a batch of multiple `task` delegations emitted
	// in one model turn run concurrently. Default false = sequential
	// (safe on a single local GPU, where concurrent worker contexts
	// serialize on one server slot and thrash each other's KV cache).
	// The app layer resolves this from the backend (parallel for cloud,
	// sequential for local) with a config override (task_parallel).
	// A single `task` call is always run inline regardless.
	TaskParallel bool
	// TaskParallelWarnLocal, when true, tells the loop the parallel
	// decision was FORCED onto a local backend; it emits a one-shot
	// NoticeEvent (KV-cache thrash, ~N× time) the first time it actually
	// runs a parallel task batch. Only meaningful with TaskParallel.
	TaskParallelWarnLocal bool
	// ThinHintMax caps each catalog hint length in runes. Zero falls
	// back to defaultThinHintMax. Only consulted when ThinTools is on.
	ThinHintMax int
	// BaseDir is the project home that relative tool paths resolve
	// against. Passed to the verifier so file checks stat the actual
	// written file (home/path) rather than CWD/path. Empty keeps the
	// legacy CWD-relative verification.
	BaseDir string
	// Writer, when non-nil, is invoked once per message the loop
	// appends to Messages. Use session.Store from F2.c.
	Writer SessionWriter
	// ToolOutputs optionally inherits durable output references without giving
	// a worker ownership of the parent conversation writer. Nil follows Writer,
	// including session switches; an explicit store keeps its configured owner.
	ToolOutputs tools.OutputPersistence
	// ImageStore optionally saves tool images to the parent session's media
	// folder without giving a worker the conversation writer. Nil uses Writer.
	ImageStore interface {
		ExternalizeImage(ctx context.Context, mediaType string, data []byte) (llm.ImageRef, error)
	}
	// ErrorLog, when non-nil, receives one F4.d-classified
	// record per failed tool call. The loop does not block
	// on this write; failures are silent.
	ErrorLog ErrorLogger
	// Reflector, when non-nil, can inject a self-review before the next
	// provider call. AdaptiveReflection makes this signal-driven so a
	// healthy local-model run does not pay for a periodic extra inference.
	Reflector Reflector
	// ReflectEvery controls the legacy fixed interval. A value <= 0
	// disables fixed checkpoints; AdaptiveReflection may still trigger
	// unless the app also omits Reflector.
	ReflectEvery int
	// AdaptiveReflection fires only after deterministic signs of trouble:
	// repeated tool failures, an identical tool-call batch, or the final
	// useful checkpoint before MaxSteps. It is the app default; the bool is
	// explicit so tests and embedders retain the legacy fixed contract.
	AdaptiveReflection bool
	// PatternInjector, when non-nil, contributes a section
	// to the system message at the start of every Run. F5.d.
	PatternInjector PatternInjector
	// CreditTracker, when non-nil, records per-turn
	// token usage. F7 budgets. A return of
	// credits.ErrBudgetExceeded short-circuits the run
	// with an ErrorEvent.
	CreditTracker CreditTracker
	// Ultrawork, when non-nil, enables F9 ultrawork mode.
	// The loop will:
	//   - detect the "ultrawork"/"ulw" keyword in the user
	//     prompt and (gates permitting) flip into
	//     full-autonomy mode
	//   - run the Sisyphus enforcer at the end of every
	//     turn so the model is re-prompted while the
	//     active /goal still has unfinished tasks
	//
	// nil means "F9 disabled", which is the default.
	Ultrawork *ultrawork.Wiring

	// Draft, when non-nil, enables F11 draft-mode
	// bridging. The policy decides WHEN to draft
	// (mode + critical tools) and WHICH model to use.
	// nil means "F11 disabled", which is the default.
	//
	// DraftProvider is the cheap model the bridge
	// calls. nil disables F11 even when Draft is
	// non-nil. main.go picks the draft model from
	// CapabilityRegistry.SuggestCheapestForTask at
	// startup; the loop never picks a model itself.
	Draft         *draft.Policy
	DraftProvider llm.Provider

	// NavigatorProvider, when non-nil, is the small side provider the
	// navigator uses for route classification instead of the main one
	// (see Loop.navProvider). main.go wires the task_model worker
	// provider or the draft provider here when one is configured; the
	// loop never picks a model itself. nil = classify on the main
	// provider.
	NavigatorProvider llm.Provider

	// DraftOverrideSink, when non-nil, receives one
	// record per "verifier overrode the draft" event.
	// The F5 reflector package provides a default
	// JSONL impl (reflect.JSONLDraftOverrideSink)
	// that writes to <home>/.supercli/reflect/.
	// nil = overrides are dropped.
	DraftOverrideSink DraftOverrideSink

	// WindowFor, when non-nil, resolves the context window
	// (tokens) for a model id. <=0 means unknown (the loop
	// falls back to a 16384 default). The callback owns the
	// resolution cascade: config context_window > provider
	// /v1/models metadata > learned limit > default.
	WindowFor func(model string) int

	// ContextWindowFor is the source-aware form of WindowFor. New front-ends
	// should use it so compaction telemetry explains whether a limit came from
	// config, provider metadata, the model catalog, learned errors, or fallback.
	// WindowFor remains supported for embedders and older tests.
	ContextWindowFor func(model string) ContextWindowResolution

	// ContextProvider is the configured connection/profile name owning the
	// active model. ScopedContextWindowFor uses it to keep manual budgets for
	// identical model IDs on different APIs isolated.
	ContextProvider string
	// ScopedContextWindowFor is preferred for provider-scoped manual budgets.
	// It runs before ContextWindowFor and may return zero to continue fallback.
	ScopedContextWindowFor func(provider, model string) ContextWindowResolution

	// Summarizer, when non-nil, enables automatic context
	// compaction: before each provider call, if the visible
	// token estimate enters the reserved generation space, the
	// conversation is summarized and replaced (same
	// machinery as /compact).
	Summarizer Summarizer

	// LearnLimit, when non-nil, is called with the limit
	// extracted from a provider context-length error so it
	// can be persisted per model.
	LearnLimit func(model string, limit int)

	// PrefillProfiles enables endpoint/model-scoped adaptive prompt budgets.
	// Profiles are persisted by the shared store in the portable data directory.
	// Nil keeps the historical hard-window-only policy for embedders/tests.
	PrefillProfiles *llm.PrefillProfiles

	// PruneProtectTokens is the size of the freshest tool-result
	// tail (estimated tokens) protected from the zero-LLM prune
	// pass (prune.go). 0 = window-scaled default. Negative
	// disables pruning entirely.
	PruneProtectTokens int

	// Stats, when non-nil, receives per-step metrics
	// (token counts, draft savings). F2.g's Memory
	// impl is the in-memory default; the persistent
	// path is out of scope for F11.
	Stats stats.Recorder
	// CompletionCheck enables the one-time completion check before a Run
	// completes (loop_completion_check.go). false = off.
	CompletionCheck bool
	// NameCheck enables the verify-before-use lookup of the names a
	// coordinator request mentions (loop_name_check.go). false = off.
	NameCheck bool
	// ComputeHint adds the "compute it with a script" line to the request
	// tail of a Run that asks for exact aggregates (compute_hint.go).
	ComputeHint bool
	// Review, when non-nil, runs one tool-free post-work review (config
	// review_model) before a file-changing Run completes. Nil = off.
	Review *PostReviewConfig
}

// CreditTracker is the F7 hook. Implementations:
//   - record (in, out) tokens per turn
//   - enforce PerSession/PerDay caps
//
// Returning credits.ErrBudgetExceeded makes the loop
// stop with an error event. Any other error is logged
// but ignored.
type CreditTracker interface {
	Record(ctx context.Context, in, out int64, model string) error
	Used() (session, daily int64)
}

// Name implements Agent.
func (l *Loop) Name() string { return "supercli-loop" }

// Run implements Agent. It appends the prompt as a user message,
// then iterates provider calls + tool executions until the model
// emits a non-tool finish reason, an error occurs, or MaxSteps is
// hit. Events stream over the returned channel in real time.
//
// The channel is closed exactly once on exit. A successful run
// ends with a DoneEvent; a failed run ends with an ErrorEvent.
// Tool calls and their results are interleaved in the stream so
// the TUI can render each step.
func (l *Loop) Run(ctx context.Context, prompt string) (<-chan Event, error) {
	return l.runTurn(ctx, prompt, false)
}

// runTurn is Run's body. wake=true is an automatic turn for finished
// background workers (RunWake): no user message is appended or persisted and
// the prompt is only a placeholder that never reaches the model.
func (l *Loop) runTurn(ctx context.Context, prompt string, wake bool) (<-chan Event, error) {
	ctx = clearHostPower(ctx)
	if prompt == "" {
		return nil, fmt.Errorf("agent.Loop.Run: prompt is empty")
	}
	if err := l.acquireConversation(ctx); err != nil {
		return nil, err
	}
	// Owned from here: the flag is read by run() on the goroutine below.
	l.wakeTurn = wake
	if _, delegated := ctx.Value(workerInvocationKey{}).(workerInvocation); !delegated {
		if s := l.WakeScheduler(); s != nil {
			if wake {
				s.WakeStarted()
			} else {
				s.UserTurn()
			}
		}
	}
	var hostPowerErr error
	ctx, hostPowerErr = l.beginHostPower(ctx)
	if hostPowerErr != nil {
		l.releaseConversation()
		return nil, hostPowerErr
	}
	hostPowerHandedOff := false
	defer func() {
		if !hostPowerHandedOff {
			l.endHostPower(ctx)
		}
	}()
	root := ""
	if writer, ok := l.writer.(interface{ MaintenanceRoot() string }); ok {
		root = writer.MaintenanceRoot()
	}
	endMaintenanceRun, maintenanceErr := maintenance.BeginPortableRun(ctx, root)
	if maintenanceErr != nil {
		l.releaseConversation()
		return nil, fmt.Errorf("chat activity lease: %w", maintenanceErr)
	}
	handedOff := false
	defer func() {
		if !handedOff {
			endMaintenanceRun()
		}
	}()
	if err := l.refreshUserInstructionsForRun(ctx); err != nil {
		l.releaseConversation()
		return nil, fmt.Errorf("refresh user instructions: %w", err)
	}
	if l.userInstructionsForRun != nil || l.userInstructions != "" {
		ctx = context.WithValue(ctx, userInstructionsContextKey{}, l.userInstructions)
	}
	if l.refreshContextWindow != nil {
		if err := l.refreshContextWindow(ctx); err != nil {
			l.releaseConversation()
			return nil, fmt.Errorf("refresh context window: %w", err)
		}
		if err := ctx.Err(); err != nil {
			l.releaseConversation()
			return nil, fmt.Errorf("refresh context window: %w", err)
		}
	}
	l.workflowTools = nil
	l.workflowRevision++
	l.resultReuse.reset()
	l.completedOps.reset()
	l.nativeRunTools, l.nativeRunSet = nil, false
	if err := l.refreshLiveContextBoundary(ctx, true); err != nil {
		l.releaseConversation()
		return nil, fmt.Errorf("refresh run context: %w", err)
	}
	if wake {
		l.downloadExportContext = ""
	} else {
		ctx, l.downloadExportContext = l.prepareUserDownloadExport(ctx, prompt)
	}
	if hostPowerInvocationFrom(ctx) != nil {
		// Stable request-only instruction; never persisted or copied via LoopConfig.
		l.downloadExportContext += "\n\n" + hostPowerInstruction
	}
	if l.userDownloadsDir != nil {
		if err := ctx.Err(); err != nil {
			l.releaseConversation()
			return nil, fmt.Errorf("prepare user download context: %w", err)
		}
	}
	// Keep only parsed metadata from raw input. Addons/provider projections
	// must not become authorization for later output directories.
	if !wake {
		l.rememberUserDownloadRequest(prompt)
	}
	// F14: hidden flags deliberately SURVIVE across Runs. /clear,
	// hide_messages and budget eviction all fire between or during
	// Runs and express durable intent ("this content is out of the
	// model's context"); resetting here made /clear a no-op for the
	// next message and invalidated the KV-cache prefix. Hides are
	// only reset where the message indices themselves become invalid
	// (compaction, LoadConversation).
	l.generationTokens, l.generationDuration = 0, 0
	l.generationIncomplete = false
	out := make(chan Event, 32)

	// F9 ultrawork: detect the keyword in the user prompt.
	// When detected AND the gates pass, switch the loop
	// into full-autonomy mode for the rest of this Run:
	//   - inject the ultrawork system-prompt section so
	//     the model knows the operating rules
	//   - reset the Sisyphus enforcer's counter (so a
	//     previously-stalled run does not poison this one)
	//
	// When the gates fail, we still return a channel — the
	// TUI gets a single ErrorEvent with the reason and the
	// channel closes. We do NOT silently fall back to
	// non-ultrawork mode; the user asked for autonomy and
	// the answer is "not yet, here's why".
	l.ultraworkMode = false
	l.ultraworkReminder = ""
	if !wake && l.ultraworkGates != nil && ultrawork.Detect(prompt) {
		res := ultrawork.CheckGates(l.ultraworkGates.Goal, l.ultraworkGates.Credit)
		if !res.OK {
			errEvent := ErrorEvent{Err: fmt.Errorf("ultrawork gate failed: %s", res.Reason)}
			out <- errEvent
			l.releaseConversation()
			close(out)
			return out, nil
		}
		l.ultraworkMode = true
		if l.ultraworkSisyphus != nil {
			l.ultraworkSisyphus.Reset()
		}

	} else {
		// Either F9 is not wired or the keyword was
		// absent. Either way, make sure ultraworkMode is
		// off for this Run so a stale flag from a
		// previous Run cannot trigger Sisyphus.
		l.ultraworkMode = false
	}

	if wake {
		// Reports are already in history (worker notifications). Deliver any
		// still queued now, while this turn owns the conversation.
		l.drainBackgroundMessages(ctx)
		l.beginInvocationPersistence()
		l.openInterjections(ctx)
		handedOff = true
		hostPowerHandedOff = true
		go func() { defer endMaintenanceRun(); l.run(ctx, prompt, out) }()
		return out, nil
	}
	invocationWriterReady := l.beginInvocationPersistence()
	userText := prompt
	// One-shot user-message addon (preflight repo context). Appended
	// to the message CONTENT only — routing/ultrawork detection above
	// still saw the user's raw words. Cleared so later Runs are clean.
	if l.nextUserAddon != "" {
		userText = prompt + "\n\n" + l.nextUserAddon
		l.nextUserAddon = ""
	}
	inputSource := llm.SourceHuman
	if _, delegated := ctx.Value(workerInvocationKey{}).(workerInvocation); delegated {
		inputSource = llm.SourceInstructions
	}
	userMsg := llm.MessageWithContextBlocks(llm.RoleUser, []llm.ContextBlock{{Source: inputSource, Text: prompt}})
	if userText != prompt {
		userMsg = llm.MessageWithContextBlocks(llm.RoleUser, []llm.ContextBlock{{Source: inputSource, Text: prompt}, {Source: llm.SourceRuntime, Text: strings.TrimPrefix(userText, prompt+"\n\n")}})
	}
	persistedUser := llm.Message{Role: llm.RoleUser, Content: prompt, Origin: &llm.ContextOrigin{Source: inputSource}}
	if len(l.nextUserImages) > 0 {
		images := l.prepareSessionImages(ctx, l.nextUserImages)
		l.nextUserImages = nil
		userMsg.Content = ""
		persistedUser.Content = ""
		// Preserve the single text part's wire layout. Origin retains the
		// known human/addon boundaries without splitting provider content.
		userMsg.Parts = append(userMsg.Parts, llm.ContentPart{Type: llm.PartTypeText, Text: userText})
		persistedUser.Parts = append(persistedUser.Parts, llm.ContentPart{Type: llm.PartTypeText, Text: prompt, Source: inputSource})
		for i := range images {
			image := images[i]
			userMsg.Parts = append(userMsg.Parts, llm.ContentPart{Type: llm.PartTypeImage, Image: &image})
			stored := image
			stored.Active = false
			persistedUser.Parts = append(persistedUser.Parts, llm.ContentPart{Type: llm.PartTypeImage, Image: &stored})
		}
		l.enableSessionImageTool()
	}
	l.Messages = append(l.Messages, userMsg)
	l.recordContextAddition(userMsg)
	// Addons are one-shot provider context, not transcript content. Persist the
	// user's raw words plus durable image refs so reopening a session never
	// exposes internal preflight/rewind markers and never loses attachments.
	if l.persist(ctx, persistedUser) && invocationWriterReady {
		l.bindInvocationPrompt()
	}
	l.openInterjections(ctx)
	handedOff = true
	hostPowerHandedOff = true
	go func() { defer endMaintenanceRun(); l.run(ctx, prompt, out) }()
	return out, nil
}

func (l *Loop) run(ctx context.Context, prompt string, out chan<- Event) {
	ctx = context.WithValue(ctx, backgroundRunKey{}, &backgroundRun{})
	// An admission marker describes only the first main call. Helpers and later
	// steps establish their own causes instead of inheriting a stale resume.
	l.nextCallReason = llm.ReasonUserInput
	if _, delegated := ctx.Value(workerInvocationKey{}).(workerInvocation); delegated {
		l.nextCallReason = llm.ReasonDelegation
	}
	wake := l.wakeTurn
	if wake {
		l.nextCallReason = llm.ReasonWorkerDelivery
	}
	if llm.CallReasonFromContext(ctx) == llm.ReasonResume {
		l.nextCallReason = llm.ReasonResume
	}
	ctx = llm.WithCallReason(ctx, llm.ReasonUnknown)
	defer close(out)
	defer l.releaseConversation()
	l.wakeProgress.Store(0)
	if wake {
		// Runs before releaseConversation (LIFO): the cap must already know
		// whether this turn made progress when a held report re-signals.
		defer func() {
			if s := l.WakeScheduler(); s != nil {
				s.WakeFinished(l.wakeProgress.Load() > 0)
			}
		}()
	}
	defer func() {
		if r := recover(); r != nil {
			l.blockHostPower(ctx)
			l.endHostPower(ctx)
			panic(r)
		}
		l.endHostPower(ctx)
	}()
	defer l.stopSpeculativeCompact() // the next Run has a different prefix
	defer l.resultReuse.reset()
	defer l.completedOps.reset()
	defer func() { l.nativeRunTools, l.nativeRunSet = nil, false }()
	l.discardPreviousReasoning = llm.DiscardPreviousReasoning()
	if l.discardPreviousReasoning {
		l.lastThinking = ""
	}
	l.toolEvidence.Store(false)
	l.concreteFailure.Store(false)
	l.failedChecks.reset()
	l.verifyTrail.reset()
	l.checkCycles.reset()
	l.emptyReplyNudges = 0
	l.lastReplyCutOff, l.cutOffContinues = false, 0
	l.runawayRetries = 0
	if wake {
		l.resetPostReview("")
	} else {
		l.resetPostReview(prompt)
	}
	l.resetCompletionCheck()
	l.finalReplyOnly = false
	l.finalReplyFallback = ""
	// Finish already-collected history even after cancellation, then rebuild
	// a dirty projection from current Messages. One bounded context covers all
	// shutdown writes, so a locked database cannot delay shutdown indefinitely.
	defer func() {
		retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		l.checkHostPowerPending(ctx)
		l.closeInterjections(ctx, retryCtx, out)
		l.retryPendingAppends(retryCtx)
		l.retryDirtyProjection(retryCtx)
		l.persistDiscoveredTools(retryCtx)
	}()
	defer func() {
		if r := recover(); r != nil {
			l.blockHostPower(ctx)
			// Send the panic as an ErrorEvent so the TUI
			// can show it instead of silently crashing.
			select {
			case out <- ErrorEvent{Err: fmt.Errorf("agent panic: %v", r)}:
			default:
			}
		}
	}()
	// A1: navigator + one-shot coordinator addons (preflight, verification).
	// Runs inside the background goroutine so Run() returns immediately.
	l.restoreDiscoveredTools(ctx)
	if len(bgcmd.Running()) > 0 {
		// Other commands run now: load facts and command status become
		// discoverable (activated when a command of this run goes to the
		// background).
		l.ensureCommandMonitorTool()
	}
	if wake {
		l.prepareWakeRoute()
	} else {
		l.prepareRunRoute(ctx, prompt)
	}
	totalUsage := Usage{}
	var reflectionProgress adaptiveReflectionProgress
	var repeatProg repeatProgress
	l.identicalFails = identicalFailureGate{}
	l.identicalWrites = identicalSuccessGate{}
	l.runMutations.Store(0)
	l.loopWin.reset()
	// F11: reset the policy's per-Run "drafted" set
	// at the start of every Run so a ModeBalanced
	// "draft once" rule applies to THIS Run, not to
	// the lifetime of the loop. The set lives in
	// the policy struct (shared by reference).
	if l.draftPolicy != nil {
		l.draftPolicy.Drafted = &map[int]struct{}{}
	}
	stepLimit := l.maxSteps
	for step := 0; step < stepLimit; step++ {
		switch l.runStep(ctx, step, out, &totalUsage, &reflectionProgress, &repeatProg, stepLimit) {
		case stepContinue:
			continue
		case stepDone, stepAbort:
			return
		}
	}
	// Only an explicit step budget or the internal backstop ends here: a
	// pause, not a failure (run_budget.go).
	out <- ErrorEvent{
		Err:   stepBudgetError(stepLimit),
		Usage: totalUsage,
		Steps: stepLimit,
	}
}

// completeOnce performs one provider Complete call and
// consumes the stream. Split out so the run loop can retry
// once after a context-overflow compaction.
