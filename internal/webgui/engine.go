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
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"supercli/internal/system/bgcmd"
	"supercli/internal/system/cmdhistory"
	"sync"
	"sync/atomic"
	"time"

	"supercli/internal/account/codexauth"
	"supercli/internal/account/credits"
	"supercli/internal/account/pricing"
	"supercli/internal/account/usagecost"
	"supercli/internal/agent"
	"supercli/internal/agent/workerstore"
	"supercli/internal/checkpoint"
	"supercli/internal/housekeeping"
	"supercli/internal/llm"
	"supercli/internal/llm/factory"
	"supercli/internal/storage"
	"supercli/internal/storage/goal"
	"supercli/internal/storage/memory"
	"supercli/internal/storage/session"
	"supercli/internal/system/config"
	systemhostpower "supercli/internal/system/hostpower"
	"supercli/internal/tools"
	"supercli/internal/tools/mcp"
)

// openDataDB opens the shared SuperCli SQLite database in dataDir.
// Callers own the returned handle and must Close it. Kept here so the
// data-panel helpers share one consistent open path with the CLI.
func openDataDB(dataDir string) (*sql.DB, error) {
	return storage.OpenAt(dataDir)
}

// Engine holds the long-lived pieces a web session needs to talk to
// the model. It is built once at server start from the resolved
// config and data directory, mirroring the CLI's runBatch wiring.
type Engine struct {
	hostPowerMu     sync.Mutex
	hostPower       *systemhostpower.Controller
	hostPowerClosed bool
	syncHub         syncHub
	// Per-conversation background-agent pumps and wake-up schedulers
	// (background_wake.go).
	bgMu         sync.Mutex
	bg           map[string]*sessionBackground
	bgClosed     bool
	chatLifetime chatLifetime
	subUsage     llm.SubscriptionUsageRefresher
	resetCredits resetCreditsService // banked ChatGPT resets (reset_credits.go)
	mu           sync.RWMutex
	cfg          config.Config
	dataDir      string
	home         string
	appProfile   string
	// explicitEcho is enabled only by the command-line --echo flag. It keeps
	// deterministic bridge/dev tests available while branded apps reject an
	// accidental echo fallback caused by unreadable configuration.
	explicitEcho bool
	caps         *llm.CapabilityRegistry
	prov         llm.Provider
	// newProgressTimer is an optional per-engine clock seam for watchdog tests.
	// Nil uses the standard wall-clock timer.
	newProgressTimer        func(time.Duration) modelProgressTimer
	localReasoningDiscovery sync.Map // endpoint+credential fingerprint -> *sync.Once
	// factory is the single provider-construction funnel: every
	// provider (main, model switches, task workers) comes out of it
	// wrapped in llm.Metered, so purpose labels, the background gate
	// and foreground preemption apply to web calls exactly like CLI
	// calls. Per-session usage rows attach via llm.WithCallSink.
	factory *factory.Factory
	// titles defers the LLM session-title summary until after the
	// first answer finished and the session sat idle; the immediate
	// title is deterministic and local (see title.go).
	titles *titleScheduler
	// learned holds per-model context limits persisted from past
	// context-length errors (<dataDir>/context_limits.json), shared
	// with the CLI so both front-ends size auto-compaction the same.
	learned         *llm.LearnedLimits
	prefillProfiles *llm.PrefillProfiles
	questionMu      sync.Mutex
	questions       map[string]tools.AskRequest
	// pendingQuestions: unanswered questions of background workers per
	// conversation (background_questions.go); guarded by questionMu.
	pendingQuestions map[string]map[string]pendingQuestion
	perfMu           sync.RWMutex
	perf             map[string]providerCallPerformance
	// offTurn counts model calls the GUI makes OUTSIDE any agent turn
	// (titles, run summaries, folder/document indexing, vision). They
	// belong to no turn, so no turn summary can carry them, but they
	// still cost the user time and money. Process-lifetime counters,
	// see run_offturn.go.
	offTurnMu    sync.Mutex
	offTurnCalls int
	offTurnUs    int64
	// sessions is opened lazily and shared by every web request. Store wraps
	// sql.DB and is safe for concurrent use; keeping one handle avoids running
	// SQLite Ping + the complete migration/FTS audit on every endpoint call.
	sessionMu  sync.Mutex
	sessions   *session.Store
	closed     bool
	costMu     sync.Mutex
	costRates  *usagecost.HistoryRates
	costClosed bool
	// Memory stores are likewise long-lived for the Engine. Cross-session
	// recall runs on every user turn, so reopening a project memory DB there
	// would waste ~8 ms and hundreds of KB of transient allocations on a local
	// machine. One shared WAL-backed Store makes the hot path just FTS5.
	memoryMu     sync.Mutex
	globalMemory *memory.Store
	// Observed homes keep their original Store when project metadata changes.
	// Running worker keepers capture a home before a possible relocation.
	projectMemory map[string]*memory.Store
	// Own one Store per backing database; multiple homes may borrow it.
	projectMemoryByDB map[string]*memory.Store
	memoryClosed      bool
	// errorLog is the shared append-only tool_errors.log handle. Web
	// runs build a fresh loop per request, so the file is opened once
	// per Engine and every loop appends to it; opening it per run
	// would mean a new file handle on every chat message.
	errorLogMu   sync.Mutex
	errorLog     *tools.ErrorLog
	errorLogOnce bool
	// goals is a shared service over the same portable SQLite database used by
	// the TUI. Keeping one handle per Engine avoids reopening and migrating the
	// database for every panel refresh and lets web agent tools observe UI edits
	// immediately.
	goalMu       sync.Mutex
	goalDB       *sql.DB
	goals        *goal.Service
	projectGoals map[string]*goal.Service
	// Daily totals reuse one lazy ledger connection. Refreshing statistics must
	// not reopen SQLite or run schema migrations, nor cache totals from the TUI.
	creditMu     sync.Mutex
	creditDB     *sql.DB
	creditLedger *credits.Storage
	creditClosed bool
	// Checkpoint metadata is workspace-specific. The GUI can hot-switch
	// projects, so cache one manager per canonical workspace rather than one
	// process-global manager.
	checkpointMu sync.Mutex
	checkpoints  map[string]*checkpoint.Manager
	// Language servers are workspace-scoped and expensive to initialize. Keep
	// one lazy code-intelligence tool per project and reuse it across requests.
	codeIntelMu sync.Mutex
	codeIntel   map[string]*tools.CodeIntel
	processMu   sync.Mutex
	processes   map[string]*tools.ProcessSession
	// One headless browser tool per Engine, shared by every chat run so an
	// open page survives between turns; closed in Close.
	browserOnce sync.Once
	browserTool *tools.Browser
	// Skill catalogs are workspace-scoped and immutable for the lifetime of a
	// process. Reuse each lazy Discoverer across UI browsing and agent turns so
	// external SKILL.md files are scanned once instead of once per request.
	skillMu      sync.Mutex
	skillCatalog map[string]*tools.Discoverer
	// mcpManagers holds one MCP runtime per project (workspaceCacheKey), each
	// with explicit config.toml servers (global + that project's file) and
	// relocatable packages from <dataDir>/mcp. A run left going in one project
	// keeps its servers while another project uses its own. Servers remain
	// stopped until mcp_bridge searches or calls one of them.
	mcpMu       sync.RWMutex
	mcpManagers map[string]*mcp.Manager
	mcpClosed   bool
	// workers is process-wide for the web application. Short-lived HTTP loops
	// share it so active delegations remain observable and stoppable after a
	// panel refresh, while the registry's existing retention bounds memory.
	workers *agent.WorkerRegistry
	// Tool counts follow the most recently built complete base registry, without
	// retaining its callbacks and the finished conversation behind task.Fn.
	diagnosticMu    sync.RWMutex
	toolDiagnostics *tools.RegistryDiagnostics
	schedules       *scheduleManager
	modelContexts   *config.ModelContextStore
	// activeRuns counts foreground chat streams currently executing. The
	// native close handler combines it with active delegated workers so an
	// idle window closes immediately and only real work triggers a warning.
	activeRuns    atomic.Int32
	activeRunMu   sync.Mutex
	activeRunIdle chan struct{}
	updateGate    sync.RWMutex
	// projectMu serializes project registration changes. Switching projects
	// does not wait for runs: every run pins the workspace it started in.
	projectMu sync.Mutex
	// mcpReloadPending defers a project-switch MCP reload until no run or
	// worker can still use the previous servers. Guarded by activeRunMu.
	mcpReloadPending bool
	// sessionRuns admits one run per conversation, so a conversation left
	// running in another project cannot be continued twice at once.
	sessionRunMu sync.Mutex
	sessionRuns  map[string]chan struct{}
	// sessionWakeRuns marks conversations held by an automatic wake-up turn.
	sessionWakeRuns map[string]bool
}

// NewEngine builds the provider and capability registry from the
// given config. home is the file-sandbox root; dataDir is where
// SuperCli state (db, memory, sessions) lives. A build failure is
// returned rather than panicking so the caller can surface it in the
// UI.
func NewEngine(cfg config.Config, home, dataDir string) (*Engine, error) {
	if home == "" {
		return nil, fmt.Errorf("webgui.NewEngine: home is empty")
	}
	caps, err := llm.NewCapabilityRegistryFromSources(dataDir, nil)
	if err != nil {
		return nil, fmt.Errorf("webgui.NewEngine: capabilities: %w", err)
	}
	if cachedPrices := pricing.LoadCache(dataDir); len(cachedPrices) > 0 {
		pricing.ApplyRates(cachedPrices)
		applyWebPricingEntries(caps, cachedPrices)
	} else if stalePrices := pricing.LoadCacheStale(dataDir); len(stalePrices) > 0 {
		// A day-old context window beats the generic remote fallback until the
		// background refresh lands (same policy as batch startup). Rates are not
		// applied from a stale cache; only metadata.
		applyWebPricingEntries(caps, stalePrices)
	}
	f := factory.New(nil, dataDir, caps)
	tc, _ := config.ResolveConfig(dataDir, home, "")
	f.SetCodexAuthOptions(codexauth.Options{ClientID: tc.CodexAuth.ClientID, Issuer: tc.CodexAuth.Issuer, BackendURL: tc.CodexAuth.BackendURL})
	// Daily per-endpoint request counter — the web front-end and any
	// bot embedding it read quota from the same store as the TUI.
	llm.InitRequestBudget(dataDir)
	prov, err := f.BuildChain(cfg, tc, llm.PurposeMain)
	if err != nil {
		return nil, fmt.Errorf("webgui.NewEngine: provider: %w", err)
	}
	eng := &Engine{
		hostPower:       systemhostpower.New(systemhostpower.Options{Execute: systemhostpower.Shutdown}),
		cfg:             cfg,
		dataDir:         dataDir,
		home:            home,
		caps:            caps,
		prov:            prov,
		factory:         f,
		learned:         llm.LoadLearnedLimits(dataDir),
		prefillProfiles: llm.LoadPrefillProfiles(dataDir),
		modelContexts:   config.LoadModelContextStore(dataDir),
		questions:       make(map[string]tools.AskRequest),
		perf:            make(map[string]providerCallPerformance),
		checkpoints:     make(map[string]*checkpoint.Manager),
		codeIntel:       make(map[string]*tools.CodeIntel),
		processes:       make(map[string]*tools.ProcessSession),
		skillCatalog:    make(map[string]*tools.Discoverer),
		projectMemory:   make(map[string]*memory.Store),
		workers:         agent.NewWorkerRegistry(),
	}
	eng.titles = newTitleScheduler(titleIdleDelay, eng.runSessionTitleLLM)
	eng.schedules = newScheduleManager(dataDir, func(workspace, prompt string) error {
		if !sameSessionWorkspace(workspace, eng.Home()) {
			return errors.New("scheduled workspace is not active")
		}
		_, err := eng.enqueueTask(context.Background(), "", prompt)
		return err
	})
	eng.providerManager().SetModelPrices(caps)
	// A broken optional package must not prevent the application from
	// opening. Discovery diagnostics remain visible in the MCP panel.
	_ = eng.reloadMCP()
	// A usage-limit error may redeem a banked reset (only when enabled).
	agent.SetUsageLimitHook(func(string, time.Time) { go eng.autoResetCredits(context.Background(), true) })
	// Every window shows who holds a conversation's bench slot.
	agent.SetBenchSlotHook(func(sid, holder string, since time.Time) { eng.syncHub.benchSlot(sid, holder, since) })
	return eng, nil
}

func (e *Engine) beginActiveRun() func() {
	if e == nil {
		return func() {}
	}
	e.updateGate.RLock()
	e.activeRunMu.Lock()
	if e.activeRuns.Load() == 0 {
		e.reloadMCPIfIdleLocked()
		e.activeRunIdle = make(chan struct{})
	}
	e.activeRuns.Add(1)
	e.activeRunMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.activeRunMu.Lock()
			if e.activeRuns.Add(-1) == 0 {
				close(e.activeRunIdle)
				e.reloadMCPIfIdleLocked()
			}
			e.activeRunMu.Unlock()
			e.updateGate.RUnlock()
		})
	}
}

// reloadMCPIfIdleLocked applies a deferred project-switch MCP reload once no
// foreground run or delegated worker can hold the previous servers. The caller
// holds activeRunMu, so no run can start between the check and the swap.
func (e *Engine) reloadMCPIfIdleLocked() {
	if !e.mcpReloadPending || e.activeRuns.Load() > 0 || (e.workers != nil && e.workers.Counts().Running > 0) {
		return
	}
	e.mcpReloadPending = false
	_ = e.reloadMCP()
}

// HasActiveWork reports whether closing the desktop window would interrupt a
// foreground response or a delegated worker. Persisted queued tasks are not
// included because they survive application shutdown.
func (e *Engine) HasActiveWork() bool {
	if e == nil {
		return false
	}
	if e.activeRuns.Load() > 0 {
		return true
	}
	return e.workers != nil && e.workers.Counts().Running > 0
}

func explicitMCPConfigs(tc config.TomlConfig, home string) map[string]mcp.ServerConfig {
	configs := make(map[string]mcp.ServerConfig, len(tc.Mcp.Servers))
	for name, sc := range tc.Mcp.Servers {
		configs[name] = mcp.ServerConfig{Command: sc.Command, Args: sc.Args, Env: sc.Env, AllowedTools: sc.AllowedTools, ImageMode: sc.ImageMode, Dir: home}
	}
	return configs
}

// loadMCPRuntime discovers the MCP servers of one project without starting
// any of them. nil means the project has no servers.
func (e *Engine) loadMCPRuntime(home string) (*mcp.Manager, error) {
	tc, err := config.ResolveConfig(e.dataDir, home, "")
	if err != nil {
		return nil, err
	}
	configs, _, err := mcp.LoadWorkspace(e.dataDir, explicitMCPConfigs(tc, home))
	if err != nil {
		return nil, err
	}
	if len(configs) == 0 {
		return nil, nil
	}
	manager := mcp.NewLeasedManager(configs, time.Minute, func() bool {
		return e.workers != nil && e.workers.Counts().Running > 0
	})
	manager.SetImageMode(tc.Mcp.ImageMode)
	return manager, nil
}

// reloadMCP replaces every cached MCP runtime after a configuration edit.
// The active project is discovered first, so a broken edit keeps the old
// runtimes; other projects rebuild theirs on their next run.
func (e *Engine) reloadMCP() error {
	home := e.Home()
	next, err := e.loadMCPRuntime(home)
	if err != nil {
		return err
	}
	_, key := workspaceCacheKey(home)
	e.mcpMu.Lock()
	if e.mcpClosed {
		e.mcpMu.Unlock()
		if next != nil {
			next.Close()
		}
		return nil
	}
	previous := e.mcpManagers
	e.mcpManagers = map[string]*mcp.Manager{key: next}
	e.mcpMu.Unlock()
	for _, manager := range previous {
		if manager != nil {
			manager.Close()
		}
	}
	return nil
}

// mcpRuntime returns the MCP runtime of the active project.
func (e *Engine) mcpRuntime() *mcp.Manager {
	return e.mcpRuntimeFor(e.Home())
}

// mcpRuntimeFor returns the MCP runtime of one project, discovering it on
// first use. No server process is started here. A discovery error is not
// cached, so a fixed configuration is picked up by the next run.
func (e *Engine) mcpRuntimeFor(home string) *mcp.Manager {
	_, key := workspaceCacheKey(home)
	e.mcpMu.RLock()
	manager, ok := e.mcpManagers[key]
	e.mcpMu.RUnlock()
	if ok {
		return manager
	}
	next, err := e.loadMCPRuntime(home)
	if err != nil {
		return nil
	}
	e.mcpMu.Lock()
	if existing, ok := e.mcpManagers[key]; ok || e.mcpClosed {
		// Another caller won the race, or the Engine closed meanwhile. The
		// discarded runtime has started nothing; StopAll keeps it tidy.
		e.mcpMu.Unlock()
		if next != nil {
			next.Close()
		}
		return existing
	}
	if e.mcpManagers == nil {
		e.mcpManagers = make(map[string]*mcp.Manager)
	}
	e.mcpManagers[key] = next
	e.mcpMu.Unlock()
	return next
}

// sessionStore returns the Engine-owned session database. Opening is lazy so
// health/model-only uses do not pay for SQLite, while the first session request
// performs migrations exactly once for the lifetime of the Engine.
func (e *Engine) sessionStore() (*session.Store, error) {
	e.sessionMu.Lock()
	defer e.sessionMu.Unlock()
	if e.closed {
		return nil, fmt.Errorf("webgui engine is closed")
	}
	if e.sessions == nil {
		store, err := session.OpenStore(e.dataDir)
		if err != nil {
			return nil, err
		}
		if err := recoverSessionMediaDeletes(store, e.dataDir); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("session media recovery: %w", err)
		}
		billingConfig := e.tomlConfig()
		if err := store.BackfillBilling(context.Background(), func(u session.UsageRecord) session.PriceSnapshot {
			return usagecost.FreezeQuote(billingConfig, u, true)
		}); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("billing migration: %w", err)
		}
		housekeeping.Start(store)
		attachCommandHistory(store) // tool-call duration history
		setBGCommandOutputDir(filepath.Join(e.dataDir, "bg-commands"))
		// The opt-in automatic work-folder cleanup skips while this
		// engine has a running/created worker or an active chat.
		housekeeping.SetWorkdirBusy(e.workdirBusy)
		e.sessions = store
		// Delegated workers are saved per conversation and resumable by id.
		if err := workerstore.Attach(context.Background(), e.workers, store); err != nil {
			log.Printf("webgui: worker persistence: %v", err)
		}
	}
	return e.sessions, nil
}

// toolErrorLog returns the shared tool_errors.log writer, opening it on
// first use. A failure to open is logged once and then treated as
// "logging off" — diagnostics must never keep a chat from running.
func (e *Engine) toolErrorLog() agent.ErrorLogger {
	e.errorLogMu.Lock()
	defer e.errorLogMu.Unlock()
	if e.errorLogOnce {
		if e.errorLog == nil {
			return nil
		}
		return e.errorLog
	}
	e.errorLogOnce = true
	logsDir := filepath.Join(e.dataDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		log.Printf("webgui: mkdir logs: %v", err)
		return nil
	}
	l, err := tools.NewErrorLog(filepath.Join(logsDir, "tool_errors.log"))
	if err != nil {
		log.Printf("webgui: open tool error log: %v", err)
		return nil
	}
	e.errorLog = l
	return l
}

// goalService returns the Engine-owned goal service, opening and migrating the
// shared portable database once. Services are created without loading their
// active goal; consumers call Refresh before using cached state to observe
// changes made by another SuperCli process without a duplicate factory read.
func (e *Engine) goalService(ctx context.Context) (*goal.Service, error) {
	return e.goalServiceAt(ctx, e.Home())
}

func (e *Engine) goalServiceAt(ctx context.Context, home string) (*goal.Service, error) {
	return e.goalServiceScope(ctx, home, "project")
}

func (e *Engine) goalServiceScope(ctx context.Context, home, scope string) (*goal.Service, error) {
	if scope != "" && scope != "project" && scope != "global" {
		return nil, fmt.Errorf("invalid goal scope %q", scope)
	}
	e.goalMu.Lock()
	defer e.goalMu.Unlock()
	e.sessionMu.Lock()
	closed := e.closed
	e.sessionMu.Unlock()
	if closed {
		return nil, fmt.Errorf("webgui engine is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.goals == nil {
		db, err := openDataDB(e.dataDir)
		if err != nil {
			return nil, err
		}
		gs := goal.NewStorage(db)
		if err := gs.Migrate(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
		e.goalDB, e.goals = db, goal.NewService(gs)
		e.projectGoals = make(map[string]*goal.Service)
	}
	key := home
	if scope == "global" {
		key = goal.GlobalProjectKey
	}
	if svc := e.projectGoals[key]; svc != nil {
		return svc, nil
	}
	projectKey := goal.GlobalProjectKey
	if scope != "global" {
		projectKey = memory.ProjectStorageKey(e.dataDir, home)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	svc := goal.NewProjectService(goal.NewStorage(e.goalDB), projectKey)
	e.projectGoals[key] = svc
	return svc, nil
}

// checkpointManager returns a long-lived manager for home. Manager serializes
// its mutable Git metadata internally; Engine only guards cache creation.
func (e *Engine) checkpointManager(home string) (*checkpoint.Manager, error) {
	store, err := e.sessionStore()
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return nil, err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(abs); resolveErr == nil {
		abs = resolved
	}
	key := filepath.Clean(abs)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	e.checkpointMu.Lock()
	defer e.checkpointMu.Unlock()
	if manager := e.checkpoints[key]; manager != nil {
		manager.SetExcludeRules(e.tomlConfigAt(home).CheckpointExclude) // settings may have changed
		return manager, nil
	}
	manager, err := checkpoint.Open(abs, e.dataDir)
	if err != nil {
		return nil, err
	}
	manager.SetExcludeRules(e.tomlConfigAt(home).CheckpointExclude)
	manager.SetUserReceiptValidator(func(ctx context.Context, sid string, seq int, id int64) (bool, error) {
		return store.IsCurrentUserReceipt(ctx, sid, session.MessageReceipt{Seq: seq, ID: id})
	})
	e.checkpoints[key] = manager
	return manager, nil
}

func (e *Engine) clearCheckpointManagers() error {
	e.checkpointMu.Lock()
	defer e.checkpointMu.Unlock()
	var result error
	for key, manager := range e.checkpoints {
		if err := manager.Clear(); err != nil {
			result = errors.Join(result, err)
			continue
		}
		delete(e.checkpoints, key)
	}
	// Uncached workspaces and failed active managers still own recovery data.
	// Only the quota collector may reclaim their stores with its own proof.
	return result
}

// Close releases Engine-owned resources after the HTTP server has drained.
// setBGCommandOutputDir points the process-wide background-command log
// directory at this engine's data. One engine per process in the product;
// the package tests run many engines in parallel and pin one directory.
var setBGCommandOutputDir = bgcmd.SetOutputDir

// attachCommandHistory makes this engine's store the process-wide destination
// of command timing records (written later by a background goroutine). The
// package tests detach it: a record queued by one test's command must not be
// written into another test's database while its directory is removed.
var attachCommandHistory = cmdhistory.Attach

func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	e.closeBackground()
	e.stopChatRuns()
	e.chatLifetime.wg.Wait()
	e.costMu.Lock()
	costRates := e.costRates
	e.costClosed = true
	e.costMu.Unlock()
	var costErr error
	if costRates != nil {
		costErr = costRates.Close()
	}
	if e.titles != nil {
		e.titles.Close()
	}
	if e.schedules != nil {
		e.schedules.Close()
		e.schedules = nil
	}
	e.mcpMu.Lock()
	mcpManagers := e.mcpManagers
	e.mcpManagers = nil
	e.mcpClosed = true
	e.mcpMu.Unlock()
	for _, manager := range mcpManagers {
		if manager != nil {
			manager.Close()
		}
	}
	e.codeIntelMu.Lock()
	codeIntel := e.codeIntel
	e.codeIntel = make(map[string]*tools.CodeIntel)
	e.codeIntelMu.Unlock()
	for _, tool := range codeIntel {
		tool.Close()
	}
	if e.browserTool != nil {
		e.browserTool.Close()
	}
	e.processMu.Lock()
	processes := e.processes
	e.processes = make(map[string]*tools.ProcessSession)
	e.processMu.Unlock()
	for _, tool := range processes {
		tool.Close()
	}
	e.errorLogMu.Lock()
	errorLog := e.errorLog
	e.errorLog = nil
	e.errorLogOnce = true
	e.errorLogMu.Unlock()
	if errorLog != nil {
		_ = errorLog.Close()
	}
	e.goalMu.Lock()
	goalDB := e.goalDB
	e.goalDB = nil
	e.goals = nil
	e.projectGoals = nil
	e.goalMu.Unlock()
	var goalErr error
	if goalDB != nil {
		goalErr = goalDB.Close()
	}
	e.creditMu.Lock()
	creditDB := e.creditDB
	e.creditDB = nil
	e.creditLedger = nil
	e.creditClosed = true
	e.creditMu.Unlock()
	var creditErr error
	if creditDB != nil {
		creditErr = creditDB.Close()
	}
	e.memoryMu.Lock()
	globalMemory := e.globalMemory
	e.globalMemory = nil
	projectMemory := e.projectMemoryByDB
	e.projectMemory = nil
	e.projectMemoryByDB = nil
	e.memoryClosed = true
	e.memoryMu.Unlock()
	if globalMemory != nil {
		_ = globalMemory.Close()
	}
	for _, store := range projectMemory {
		if store != nil {
			_ = store.Close()
		}
	}

	e.sessionMu.Lock()
	if e.closed {
		e.sessionMu.Unlock()
		return nil
	}
	e.closed = true
	store := e.sessions
	e.sessions = nil
	e.sessionMu.Unlock()
	if store != nil {
		if err := store.Close(); err != nil {
			return errors.Join(err, goalErr, creditErr, costErr)
		}
	}
	return errors.Join(goalErr, creditErr, costErr)
}

// sharedBrowser returns the Engine's browser tool, creating it on first use.
func (e *Engine) sharedBrowser() *tools.Browser {
	e.browserOnce.Do(func() { e.browserTool = tools.NewBrowser() })
	return e.browserTool
}
