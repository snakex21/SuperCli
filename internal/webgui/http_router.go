package webgui

import (
	"crypto/subtle"
	"embed"
	"io/fs"
	"net/http"
	"strings"

	"supercli/internal/system/browser"
)

//go:embed assets/*
var assetsFS embed.FS

//go:embed shared-ui/*
var sharedUIFS embed.FS

// Handler builds the HTTP routing for the web GUI. It serves the
// embedded front-end at / and the JSON/SSE API under /api/. The
// returned handler is safe for concurrent use; each request opens its
// own short-lived stores so there is no shared mutable state.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	sharedUI, err := fs.Sub(sharedUIFS, "shared-ui")
	if err != nil {
		panic("webgui: embed shared UI: " + err.Error())
	}
	mux.Handle("/.__supercli/ui/", http.StripPrefix("/.__supercli/ui/", http.FileServer(http.FS(sharedUI))))

	// Static front-end from the embedded assets directory.
	sub, err := fs.Sub(assetsFS, "assets")
	if err != nil {
		// Embedded FS is built at compile time; a Sub failure is a
		// programming error, so panicking here is correct — it can
		// only fire in a broken build, never at runtime in the field.
		panic("webgui: embed assets: " + err.Error())
	}
	if s.uiHandler != nil {
		mux.Handle("/", s.uiHandler)
	} else {
		// index.html with the boot state; versioned, gzipped assets.
		mux.Handle("/", newStaticAssets(sub).handler(s, mux))
	}

	// JSON read APIs for the side panels.
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/sessions", s.handleSessions)
	mux.HandleFunc("/api/sync", s.handleSync)
	mux.HandleFunc("/api/sync/ws", s.handleSyncWebSocket)
	mux.HandleFunc("/api/sync/stop", s.handleSyncStop)
	mux.HandleFunc("/api/transcript", s.handleTranscript)
	mux.HandleFunc("/api/tool-output", s.handleSavedToolOutput)
	mux.HandleFunc("/api/tasks", s.handleTasks)
	mux.HandleFunc("/api/schedules", s.handleSchedules)
	mux.HandleFunc("/api/workers", s.handleWorkers)
	mux.HandleFunc("/api/workers/observations", s.handleWorkerObservations)
	mux.HandleFunc("/api/workers/activity", s.handleWorkerActivity)
	mux.HandleFunc("/api/auto-resume", s.handleAutoResume)
	mux.HandleFunc("/api/bench-slot", s.handleBenchSlot)
	mux.HandleFunc("/api/background/resume", s.handleBackgroundResume)
	mux.HandleFunc("/api/questions", s.handlePendingQuestions)
	mux.HandleFunc("/api/doctor", s.handleDoctor)
	mux.HandleFunc("/api/session/rewind", s.handleSessionRewind)
	mux.HandleFunc("/api/session/message/edit", s.handleSessionMessageEdit)
	mux.HandleFunc("/api/memory", s.handleMemory)
	mux.HandleFunc("/api/memory/status", s.handleMemoryStatus)
	mux.HandleFunc("/api/folder-indexing", s.handleFolderIndexing)
	mux.HandleFunc("/api/vision/transcribe", s.handleVisionTranscribe)
	mux.HandleFunc("/api/document/export", s.handleDocumentExport)
	mux.HandleFunc("/api/document/export/save", s.handleDocumentExportSave)
	mux.HandleFunc("/api/document/import", s.handleDocumentImport)
	mux.HandleFunc("/api/skills", s.handleSkills)
	mux.HandleFunc("/api/projects", s.handleProjects)
	mux.HandleFunc("/api/goal", s.handleGoal)
	mux.HandleFunc("/api/darwin", s.handleDarwin)
	mux.HandleFunc("/api/stats", s.handleStats)
	mux.HandleFunc("/api/stats/history", s.handleStatsHistory)
	mux.HandleFunc("/api/usage", s.handleUsage)
	mux.HandleFunc("/api/costs", s.handleCosts)
	mux.HandleFunc("/api/costs/rates", s.handleCostRates)
	mux.HandleFunc("/api/costs/ready", s.handleCostRatesReady)
	mux.HandleFunc("/api/models", s.handleModels)
	mux.HandleFunc("/api/model", s.handleModel)
	mux.HandleFunc("/api/model/price", s.handleModelPrice)
	mux.HandleFunc("/api/model/context", s.handleModelContext)
	mux.HandleFunc("/api/model/toggle", s.handleModelToggle)
	mux.HandleFunc("/api/model/visibility", s.handleModelVisibility)
	mux.HandleFunc("/api/model/default", s.handleModelDefault)
	mux.HandleFunc("/api/reasoning", s.handleReasoning)
	mux.HandleFunc("/api/model/fast", s.handleFastMode)
	mux.HandleFunc("/api/orchestrator", s.handleOrchestrator)
	mux.HandleFunc("/api/config", s.handleConfigKnobs)
	mux.HandleFunc("/api/housekeeping/workdirs", s.handleWorkdirCleanup)
	mux.HandleFunc("/api/providers", s.handleProviders)
	mux.Handle("/api/provider/key/reveal", s.withSecretLocalOnly(http.HandlerFunc(s.handleProviderKeyReveal)))
	mux.HandleFunc("/api/provider/scan", s.handleProviderScan)
	mux.HandleFunc("/api/provider/rename", s.handleProviderRename)
	mux.HandleFunc("/api/provider/icons", s.handleProviderIcons)
	mux.HandleFunc("/api/provider/logo", s.handleProviderLogo)
	mux.HandleFunc("/api/provider/usage", s.handleProviderUsage)
	mux.HandleFunc("/api/provider/diagnostics", s.handleProviderDiagnostics)
	mux.HandleFunc("/api/codex/accounts", s.handleCodexAccounts)
	mux.HandleFunc("/api/codex/login", s.handleCodexLogin)
	mux.HandleFunc("/api/codex/logout", s.handleCodexLogout)
	mux.HandleFunc("/api/codex/refresh", s.handleCodexRefresh)
	mux.HandleFunc("/api/codex/usage", s.handleCodexUsage)
	mux.HandleFunc("/api/codex/rotation", s.handleCodexRotation)
	mux.HandleFunc("/api/subscription/usage/auto", s.handleSubscriptionUsageAuto)
	mux.HandleFunc("/api/subscription/reset-credits", s.handleResetCredits)
	mux.HandleFunc("/api/subscription/reset-credits/redeem", s.handleResetCreditRedeem)
	mux.Handle("/api/claude/account", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeAccount)))
	mux.Handle("/api/claude/login", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeLogin)))
	mux.Handle("/api/claude/logout", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeLogout)))
	mux.Handle("/api/claude/usage", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeUsage)))
	mux.Handle("/api/claude/refresh", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeRefresh)))
	mux.Handle("/api/claude/accounts", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeAccounts)))
	mux.Handle("/api/claude/activate", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeActivate)))
	mux.Handle("/api/claude/rotation", s.withSecretLocalOnly(http.HandlerFunc(s.handleClaudeRotation)))
	mux.HandleFunc("/api/context", s.handleContext)
	mux.HandleFunc("/api/context/compact", s.handleContextCompact)

	// UI preferences (theme/fonts/keybinds/etc.) persisted server-side
	// so they survive restarts despite the per-launch random port that
	// would otherwise reset browser localStorage.
	mux.HandleFunc("/api/settings", s.handleUISettings)
	mux.HandleFunc("/api/runtime", s.handleRuntime)
	mux.Handle("/api/update", s.withSecretLocalOnly(http.HandlerFunc(s.handleUpdate)))
	mux.Handle("/api/update/notice", s.withSecretLocalOnly(http.HandlerFunc(s.handleUpdateNotice)))
	mux.Handle("/api/update/progress", s.withSecretLocalOnly(http.HandlerFunc(s.handleUpdateProgress)))
	mux.HandleFunc("/locales/en.js", s.handleLocaleBootstrap)
	mux.HandleFunc("/api/runtime/logs", s.handleRuntimeLogs)
	mux.HandleFunc("/api/nestcafe/update", s.handleNestCafeUpdate)
	mux.HandleFunc("/api/integrations/thunderbird", s.handleThunderbirdIntegration)
	mux.HandleFunc("/api/integrations/thunderbird/xpi", s.handleThunderbirdXPI)
	// Pairing hands out a one-time code: only the local desktop window may ask.
	mux.Handle("/api/integrations/thunderbird/pair", s.withSecretLocalOnly(http.HandlerFunc(s.handleThunderbirdPair)))
	mux.Handle("/api/integrations/thunderbird/pair/cancel", s.withSecretLocalOnly(http.HandlerFunc(s.handleThunderbirdPairCancel)))
	mux.Handle("/api/integrations/thunderbird/unpair", s.withSecretLocalOnly(http.HandlerFunc(s.handleThunderbirdUnpair)))
	mux.HandleFunc("/api/data/status", s.handleDataStatus)
	mux.HandleFunc("/api/data/clear", s.handleDataClear)
	mux.HandleFunc("/api/data/export", s.handleDataExport)
	mux.Handle("/api/data/export/full", s.withSecretLocalOnly(http.HandlerFunc(s.handleDataExportFull)))
	mux.Handle("/api/data/import", s.withSecretLocalOnly(http.HandlerFunc(s.handleDataImport)))
	mux.HandleFunc("/api/session/export", s.handleSessionExport)
	mux.Handle("/api/session/import", s.withSecretLocalOnly(http.HandlerFunc(s.handleSessionImport)))

	// MCP server management
	mux.HandleFunc("/api/mcp/servers", s.handleMcpServers)
	mux.Handle("/api/mcp/config", s.withSecretLocalOnly(http.HandlerFunc(s.handleMcpConfig)))
	mux.HandleFunc("/api/mcp/add", s.handleMcpAdd)
	mux.HandleFunc("/api/mcp/remove", s.handleMcpRemove)
	mux.HandleFunc("/api/mcp/folder", s.handleMcpFolder)
	mux.HandleFunc("/api/mcp/image_mode", s.handleMcpImageMode)

	// File browser & editor
	mux.HandleFunc("/api/files", s.handleFiles)
	mux.HandleFunc("/api/file/read", s.handleFileRead)
	mux.HandleFunc("/api/file/write", s.handleFileWrite)

	if s.phone != nil {
		mux.Handle("/api/phone/status", s.withSecretLocalOnly(http.HandlerFunc(s.handlePhoneStatus)))
		mux.Handle("/api/phone/start", s.withSecretLocalOnly(http.HandlerFunc(s.handlePhoneStart)))
		mux.Handle("/api/phone/stop", s.withSecretLocalOnly(http.HandlerFunc(s.handlePhoneStop)))
		mux.Handle("/api/phone/pair", s.withSecretLocalOnly(http.HandlerFunc(s.handlePhonePair)))
	}
	mux.Handle("/api/provider-key", s.withSecretLocalOnly(http.NotFoundHandler()))
	// Both transports run the same chat handler and emit the same SSE frames.
	mux.HandleFunc("/api/chat/ws", s.handleChatWebSocket)
	mux.HandleFunc("/api/chat", s.handleChat)
	mux.HandleFunc("/api/chat/completion", s.handleChatCompletion)
	mux.HandleFunc("/api/host-power", s.handleHostPower)
	mux.HandleFunc("/api/host-power/cancel", s.handleHostPowerCancel)
	mux.HandleFunc("/api/question/answer", s.handleQuestionAnswer)
	mux.HandleFunc("/api/question/image", s.handleQuestionImage)
	mux.HandleFunc("/api/checkpoint", s.handleCheckpoint)
	mux.HandleFunc("/api/checkpoint/rewind", s.handleCheckpointRewind)
	mux.HandleFunc("/api/checkpoint/lesson", s.handleCheckpointLesson)
	mux.HandleFunc("/api/test/hard", s.handleHardTest)
	mux.HandleFunc("/api/prompt/profile", s.handlePromptProfile)
	mux.HandleFunc("/api/user-instructions", s.handleUserInstructions)
	mux.HandleFunc("/api/scratchpad", s.handleScratchpad)

	// User-invoked site preview and system browser.
	mux.HandleFunc("/api/browser/resolve", siteBrowserHandler(false, nil))
	mux.HandleFunc("/api/browser/open", siteBrowserHandler(true, browser.Open))

	// Native folder picker (Windows dialog)
	mux.HandleFunc("/api/folder-picker", s.handleFolderPicker)
	mux.HandleFunc("/api/file-picker", s.handleFilePicker)
	mux.HandleFunc("/api/attachment/upload", s.handleAttachmentUpload)
	mux.HandleFunc("/api/attachment/preview", s.handleAttachmentPreview)
	mux.HandleFunc("/api/attachment/document-preview", s.handleAttachmentDocumentPreview)
	mux.HandleFunc("/api/folder/open", s.handleOpenFolder)
	mux.HandleFunc("/api/path/open", s.handleOpenPath)
	mux.HandleFunc("/api/file-link", s.handleFileLink)

	return withStartupTiming(s.withLocalGuard(mux))
}

// withSecretLocalOnly protects endpoints that return plaintext credentials.
// It deliberately ignores allowRemote so this endpoint never returns a stored
// key to a non-loopback peer. Host and the actual socket peer must both be
// loopback to also resist a spoofed Host header / DNS rebinding. This is an
// endpoint-specific safeguard; remote mode's session token is checked by the
// outer access guard before this stricter loopback-only rule.
func (s *Server) withSecretLocalOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalRequest(r) {
			http.Error(w, "forbidden: secret is local-only", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const (
	remoteSessionCookie   = "supercli_remote_session"
	localSessionBootstrap = "/.__supercli/session"
)

// withLocalGuard protects both local and explicitly remote launches.
//
// In normal local mode both the Host header and the actual TCP peer must be
// loopback. Checking only Host is insufficient because a remote client can
// spoof it. In --allow-remote mode every remote request requires a fresh
// per-process token via HTTP Basic, Bearer, or an HttpOnly session cookie. A
// browser therefore gets a native login prompt without any custom-UI changes.
// The desktop window obtains its cookie through a dedicated bootstrap path
// which itself accepts loopback peers only.
func (s *Server) withLocalGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.phoneGuard(w, r, next) {
			return
		}
		loopback := isLocalRequest(r)
		if !s.allowRemote && !loopback {
			http.Error(w, "forbidden: local-only server", http.StatusForbidden)
			return
		}
		if s.allowRemote && r.URL.Path == localSessionBootstrap {
			if !loopback || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				http.Error(w, "forbidden: local bootstrap only", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name:     remoteSessionCookie,
				Value:    s.sessionToken,
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
				Secure:   r.TLS != nil,
			})
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		if s.allowRemote && !s.hasValidSessionToken(r) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Add("WWW-Authenticate", `Basic realm="SuperCli remote", charset="UTF-8"`)
			w.Header().Add("WWW-Authenticate", `Bearer realm="SuperCli"`)
			http.Error(w, "unauthorized: remote session token required", http.StatusUnauthorized)
			return
		}
		if !guardPreviewOrigin(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hasValidSessionToken(r *http.Request) bool {
	provided := ""
	if fields := strings.Fields(r.Header.Get("Authorization")); len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") {
		provided = fields[1]
	}
	if provided == "" {
		if _, password, ok := r.BasicAuth(); ok {
			provided = password
		}
	}
	if provided == "" {
		if cookie, err := r.Cookie(remoteSessionCookie); err == nil {
			provided = cookie.Value
		}
	}
	return provided != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(s.sessionToken)) == 1
}

func (s *Server) bootstrapLaunchURL(baseURL string) string {
	if !s.allowRemote {
		return baseURL
	}
	return strings.TrimRight(baseURL, "/") + localSessionBootstrap
}
