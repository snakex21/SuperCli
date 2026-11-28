// Package tools is the public compatibility facade for SuperCli tools.
//
// Implementations live in domain subpackages (core, files, office, web,
// search, ...), but callers can keep importing supercli/internal/tools and use
// the historical API: tools.NewRegistry(), tools.NewReadLines(), tools.Tool,
// tools.Result, etc. This keeps application code stable while the file layout
// stays readable for humans and AI agents.
package tools

import (
	"supercli/internal/tools/browser"
	"supercli/internal/tools/codeintel"
	"supercli/internal/tools/core"
	"supercli/internal/tools/files"
	"supercli/internal/tools/headless"
	"supercli/internal/tools/interactive"
	"supercli/internal/tools/mail"
	"supercli/internal/tools/media"
	"supercli/internal/tools/memorytools"
	"supercli/internal/tools/office"
	"supercli/internal/tools/processsession"
	"supercli/internal/tools/scratchpad"
	"supercli/internal/tools/search"
	"supercli/internal/tools/skills"
	"supercli/internal/tools/usertools"
	"supercli/internal/tools/web"
	"supercli/internal/tools/workflow"
)

// Lazy language-server code intelligence.
type CodeIntel = codeintel.Tool

var NewCodeIntel = codeintel.New

// Bounded long-running command sessions.
type ProcessSession = processsession.Tool

var NewProcessSession = processsession.New

// Lazy local QMP/WebDriver control, no runtime dependency when unused.
var NewHeadlessControl = headless.New

// Core contracts and registry.
type (
	Tool                     = core.Tool
	Result                   = core.Result
	ImageContent             = core.ImageContent
	ToolProgress             = core.ToolProgress
	OutputPersistence        = core.OutputPersistence
	Registry                 = core.Registry
	PreparedInvocation       = core.PreparedInvocation
	RegistryDiagnostics      = core.RegistryDiagnostics
	RegistryDiagnosticCounts = core.RegistryDiagnosticCounts
	CatalogEntry             = core.CatalogEntry
	Check                    = core.Check
	VerifyVerdict            = core.VerifyVerdict
	Verifier                 = core.Verifier
	VerifyFn                 = core.VerifyFn
	DefaultVerifier          = core.DefaultVerifier
	Category                 = core.Category
	Verdict                  = core.Verdict
	Action                   = core.Action
	Policy                   = core.Policy
	Classifier               = core.Classifier
	ErrorRecord              = core.ErrorRecord
	ErrorLog                 = core.ErrorLog
)

const (
	CategoryUnknown     = core.CategoryUnknown
	CategoryModel       = core.CategoryModel
	CategoryProgram     = core.CategoryProgram
	CategoryEnvironment = core.CategoryEnvironment

	ActionRetry         = core.ActionRetry
	ActionRetryWithHint = core.ActionRetryWithHint
	ActionSwitchModel   = core.ActionSwitchModel
	ActionLogAndSurface = core.ActionLogAndSurface
	ActionAskUser       = core.ActionAskUser
	ActionSkip          = core.ActionSkip
)

var (
	ErrUnknownTool        = core.ErrUnknownTool
	NewRegistry           = core.NewRegistry
	WithOutputPersistence = core.WithOutputPersistence
	WithToolProgress      = core.WithToolProgress
	ReportToolProgress    = core.ReportToolProgress
	FormatToolProgress    = core.FormatToolProgress
	CoerceArgs            = core.CoerceArgs
	ApplyVerification     = core.ApplyVerification
	NewErrorLog           = core.NewErrorLog
	CatalogEntries        = core.CatalogEntries
	RenderCatalog         = core.RenderCatalog
	EstimateSchemaTokens  = core.EstimateSchemaTokens
	EstimateCatalogTokens = core.EstimateCatalogTokens
)

type Scratchpad = scratchpad.Scratchpad

var NewScratchpad = scratchpad.New

// File-system tools.
type (
	Copy        = files.Copy
	CreateFile  = files.CreateFile
	ListDirTool = files.ListDirTool
	MakeDir     = files.MakeDir
	Move        = files.Move
	PatchFile   = files.PatchFile
	ReadContext = files.ReadContext
	ReadLines   = files.ReadLines
	ReadMany    = files.ReadMany
	Trash       = files.Trash
	EditFiles   = files.EditFiles
	WriteFile   = files.WriteFile
)

var (
	NewCopy        = files.NewCopy
	NewCreateFile  = files.NewCreateFile
	NewListDir     = files.NewListDir
	NewDirSize     = files.NewDirSize
	NewMakeDir     = files.NewMakeDir
	NewMove        = files.NewMove
	NewPatchFile   = files.NewPatchFile
	NewReadContext = files.NewReadContext
	NewReadLines   = files.NewReadLines
	NewReadMany    = files.NewReadMany
	NewTrash       = files.NewTrash
	NewEditFiles   = files.NewEditFiles
	NewWriteFile   = files.NewWriteFile
)

// Office/archive/document tools.
type (
	EditDocxTool = office.EditDocxTool
	EditXlsxTool = office.EditXlsxTool
	ReadDocxTool = office.ReadDocxTool
	ReadPdfTool  = office.ReadPdfTool
	ReadXlsxTool = office.ReadXlsxTool
	ReadZipTool  = office.ReadZipTool
	ZipEntry     = office.ZipEntry
)

const (
	DefaultMaxDocxBytes       = office.DefaultMaxDocxBytes
	DefaultMaxDocxParagraph   = office.DefaultMaxDocxParagraph
	DefaultMaxDocxOutput      = office.DefaultMaxDocxOutput
	DefaultMaxXlsxBytes       = office.DefaultMaxXlsxBytes
	DefaultMaxXlsxCells       = office.DefaultMaxXlsxCells
	DefaultMaxXlsxOutput      = office.DefaultMaxXlsxOutput
	DefaultMaxPdfBytes        = office.DefaultMaxPdfBytes
	DefaultMaxPdfPages        = office.DefaultMaxPdfPages
	DefaultMaxPdfOutput       = office.DefaultMaxPdfOutput
	DefaultMaxZipBytes        = office.DefaultMaxZipBytes
	DefaultMaxZipEntries      = office.DefaultMaxZipEntries
	DefaultMaxExtractedBytes  = office.DefaultMaxExtractedBytes
	DefaultMaxSingleFileBytes = office.DefaultMaxSingleFileBytes
)

var (
	NewEditDocx = office.NewEditDocx
	NewEditXlsx = office.NewEditXlsx
	NewReadDocx = office.NewReadDocx
	NewReadPdf  = office.NewReadPdf
	NewReadXlsx = office.NewReadXlsx
	NewReadZip  = office.NewReadZip
	IsXlsx      = office.IsXlsx
)

// Web tools.
type (
	WebFetch        = web.WebFetch
	WebDownload     = web.WebDownload
	WebSearch       = web.WebSearch
	WebSearchResult = web.WebSearchResult
	// HostedSearchConfig enables optional provider-hosted web search.
	HostedSearchConfig = web.HostedSearchConfig
	// Browser is the headless browser tool.
	Browser = browser.Tool
)

var (
	NewWebFetch = web.NewWebFetch
	// NewBrowser is the single headless-browser tool (open/click/type/read).
	NewBrowser     = browser.New
	NewWebDownload = web.NewWebDownload
	NewWebSearch   = web.NewWebSearch
	// NewConfiguredWebSearch builds web_search/web_lookup from [web_search].
	NewConfiguredWebSearch = web.NewConfiguredWebSearch
	// CloseBrowsers closes every headless browser at application shutdown.
	CloseBrowsers = browser.CloseAll
)

// Search/meta tools.
type (
	Index         = search.Index
	IndexedTool   = search.IndexedTool
	SearchResult  = search.SearchResult
	SearchCode    = search.SearchCode
	SearchHistory = search.SearchHistory
	SessionRecall = search.SessionRecall
	ToolSearcher  = search.ToolSearcher
)

var (
	NewInMemoryIndex = search.NewInMemoryIndex
	NewFileIndex     = search.NewFileIndex
	NewSearchCode    = search.NewSearchCode
	NewSearchHistory = search.NewSearchHistory
	NewToolSearcher  = search.NewToolSearcher
)

// Memory tools.
type (
	MemoryKeeper   = memorytools.MemoryKeeper
	HybridSearcher = memorytools.HybridSearcher
	Remember       = memorytools.Remember
	Recall         = memorytools.Recall
)

var (
	NewRemember     = memorytools.NewRemember
	NewRememberDual = memorytools.NewRememberDual
	NewRecall       = memorytools.NewRecall
	NewRecallDual   = memorytools.NewRecallDual
)

// User tools.
type (
	UserToolDef    = usertools.UserToolDef
	UserToolLoader = usertools.UserToolLoader
)

var (
	ErrUnsafeCommand  = usertools.ErrUnsafeCommand
	NewUserToolLoader = usertools.NewUserToolLoader
)

// Skills.
type (
	Skill        = skills.Skill
	Source       = skills.Source
	Discoverer   = skills.Discoverer
	SkillApplier = skills.SkillApplier
)

var (
	NewDiscoverer             = skills.NewDiscoverer
	NewDiscovererWithBuiltins = skills.NewDiscovererWithBuiltins
	NewSkillApplier           = skills.NewSkillApplier
)

// Media / user interaction.
type (
	ReadImageTool      = media.ReadImageTool
	SendScreenshotTool = media.SendScreenshotTool
	ClipboardCapture   = media.ClipboardCapture
	AskUser            = interactive.AskUser
	AskRequest         = interactive.AskRequest
	AskOption          = interactive.AskOption
	AskAnswer          = interactive.AskAnswer
)

const DefaultMaxScreenshotBytes = media.DefaultMaxScreenshotBytes

var (
	NewReadImage        = media.NewReadImage
	SupportedImageMIMEs = media.SupportedImageMIMEs
	NewSendScreenshot   = media.NewSendScreenshot
	NewShowMedia        = media.NewShowMedia
	NewAskUser          = interactive.NewAskUser
	WithAskChannel      = interactive.WithAskChannel
	// Conversation-level question route for detached workers.
	WithDurableAskChannel = interactive.WithDurableAskChannel
	DurableAskChannel     = interactive.DurableAskChannel
)

// Host approval gate for risky tool operations (see core/approval.go).
type (
	ApprovalGate    = interactive.ApprovalGate
	ApprovalCard    = interactive.ApprovalCard
	ApprovalRequest = core.ApprovalRequest
)

var (
	SetDefaultApprover  = core.SetDefaultApprover
	WithApprovalSession = core.WithApprovalSession
	WithApprover        = core.WithApprover
)

// Workflow / agent-facing tools.
type (
	CheckLibraryAlternatives = workflow.CheckLibraryAlternatives
	Consult                  = workflow.Consult
	CtxExecuteTool           = workflow.CtxExecuteTool
	GoalTool                 = workflow.GoalTool
	HideMessages             = workflow.HideMessages
	Hider                    = workflow.Hider
)

var (
	NewCheckLibraryAlternatives = workflow.NewCheckLibraryAlternatives
	NewConsult                  = workflow.NewConsult
	NewCtxExecuteTool           = workflow.NewCtxExecuteTool
	NewGoalTool                 = workflow.NewGoalTool
	NewHideMessages             = workflow.NewHideMessages
)

// Mail.
type OutlookMail = mail.OutlookMail
type ThunderbirdMail = mail.ThunderbirdMail
type OutlookIndexMessage = mail.OutlookIndexMessage
type ThunderbirdBridgeStatus = mail.ThunderbirdBridgeStatus
type ThunderbirdPairingCode = mail.ThunderbirdPairingCode

var (
	NewOutlookMail             = mail.NewOutlookMail
	NewThunderbirdMail         = mail.NewThunderbirdMail
	IndexOutlookMessages       = mail.IndexOutlookMessages
	ThunderbirdBridgeStatusFor = mail.ThunderbirdBridgeStatusFor
	StartThunderbirdPairing    = mail.StartThunderbirdPairing
	CancelThunderbirdPairing   = mail.CancelThunderbirdPairing
	UnpairThunderbird          = mail.UnpairThunderbird
)
