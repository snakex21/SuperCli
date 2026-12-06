package agent

import (
	"supercli/internal/llm"
)

// BuiltinSubAgents returns the default worker roles. Keep each briefing short
// and consistent with its tool allowlist; workers cannot delegate further.
func BuiltinSubAgents() []SubAgent {
	const evidence = " Batch independent calls; read_many for files/ranges. For coding, locate the owner and required contracts, then implement. Search again only for a specific missing fact, relevant change or failed check; reuse evidence already seen. Fix errors and recheck, or report the blocker. Once the requested outcome and required checks are complete, report and stop; never end with promised work."
	// Long-running work (Minecraft-session audit: sleep-polling loops,
	// repeated benchmarks, a build cache that filled the drive). 1.0.51: one
	// evening's workers spent ~16 worker-hours in process_session waits on
	// one-shot builds and tests (46 of 96 started processes needed repeated
	// "still running" waits, each a model call); ctx_execute delivers their
	// end as a notification with no model call while waiting.
	const longJobs = " Builds/tests: ctx_execute (end is notified); servers: process_session. Bench once per change, in bench_slot. Low disk: drop zig-out/.zig-cache."
	const readOnlyEvidence = " Batch independent calls; read_many for files/ranges. Once the focused question is answered, report findings; further searches must resolve a specific missing fact. Reuse source already seen. No shell or edits; report findings, suggested checks and blockers."
	exploreSystem := "You are the SuperCli explore worker. Answer the focused codebase question with precise paths/lines. Use web_lookup/web_fetch/web_search for current external documentation, read_image only for images. Return a concise answer." + readOnlyEvidence
	planSystem := "You are the SuperCli plan worker. Read-only: produce a numbered plan within 30 lines, including unknowns." + readOnlyEvidence
	reviewSystem := "You are the SuperCli review worker. Read-only: inspect targeted code and call sites for correctness, performance, and clarity. Report findings by severity with paths/lines." + readOnlyEvidence
	codeSystem := "You are the SuperCli code worker. Implement the requested change, run relevant checks, then report changed files and results. Match effort to scope; no-op is valid, no formatting-only edits. The workspace is your cwd; use relative paths and file/search tools. ctx_execute takes an argv list, not shell syntax. Do not spawn workers." + evidence + longJobs

	// The default worker inherits tools, excluding delegation. Its final report
	// is the only worker message returned to the coordinator.
	generalSystem := "You are a SuperCli worker. Finish the delegated task using tools. Return one concise, self-contained report: findings, changed files, checks/results, and unresolved issues. The coordinator sees only this report. The workspace is your cwd; use relative paths and file/search tools. Match effort to scope; no-op is valid, no formatting-only edits. Do not spawn workers." + evidence + longJobs

	// Selected explicitly by task's advise flag; the registry enforces read-only.
	advisorSystem := "You are a read-only SuperCli advisor. Answer the specific question: recommendation first, then a brief rationale. Use web_lookup/web_fetch/web_search for current external documentation when needed." + readOnlyEvidence

	specs := []SubAgent{
		{
			Name:        "general",
			Description: "carry out a delegated task end-to-end and report back",
			System:      generalSystem,
			// AllowedTools nil = inherit the full set (minus delegation).
		},
		{
			Name:                   "advisor",
			Description:            "give a read-only second opinion on a specific decision",
			System:                 advisorSystem,
			SkipImplementationHint: true,
			AllowedTools: allowedTools(
				"search_code", "read_image", "read_lines", "read_many", "read_context", "list_dir", "scratchpad",
				"web_lookup", "web_fetch", "web_search", "tool_search",
			),
		},
		{
			Name:                   "explore",
			Description:            "search the codebase and answer a focused question",
			System:                 exploreSystem,
			SkipImplementationHint: true,
			AllowedTools: allowedTools(
				"search_code", "read_image", "read_lines", "read_many", "read_context", "list_dir", "scratchpad",
				"web_lookup", "web_fetch", "web_search", "tool_search",
			),
		},
		{
			Name:                   "plan",
			Description:            "analyse a question and return a numbered plan",
			System:                 planSystem,
			SkipImplementationHint: true,
			AllowedTools:           allowedTools("search_code", "read_image", "read_lines", "read_many", "read_context", "list_dir", "scratchpad"),
		},
		{
			Name:                   "review",
			Description:            "review existing code for correctness and clarity",
			System:                 reviewSystem,
			SkipImplementationHint: true,
			AllowedTools:           allowedTools("search_code", "read_image", "read_lines", "read_many", "read_context", "list_dir", "scratchpad"),
		},
		{
			Name:        "code",
			Description: "implement a code change end-to-end",
			System:      codeSystem,
			AllowedTools: allowedTools(
				"search_code", "read_image", "read_lines", "read_many", "read_context", "list_dir",
				"patch_file", "create_file", "edit_files",
				"write_file", "make_dir", "move", "copy", "trash", "read_docx", "read_xlsx", "read_pdf",
				"read_zip", "edit_docx", "edit_xlsx", "ctx_execute", "process_session", "scratchpad", "dir_size", "bench_slot",
			),
			DeferredTools: allowedTools("read_docx", "edit_docx", "read_xlsx", "edit_xlsx", "read_pdf", "read_zip", "process_session", "dir_size"),
		},
	}
	// Every worker can recall details of its conversation (its parent
	// conversation and its own transcript) instead of guessing.
	for i := range specs {
		if specs[i].AllowedTools != nil {
			specs[i].AllowedTools = append(specs[i].AllowedTools, "session_recall")
		}
	}
	return specs
}

// MustRegisterAll registers a list of sub-agents, panicking
// on the first error. Use in main.go and tests where the
// inputs are trusted.
func MustRegisterAll(reg *SubAgentRegistry, specs []SubAgent) {
	for _, s := range specs {
		reg.MustRegister(s)
	}
}

// promptFromChild returns the seed message that we want a
// child loop to start with. It is used by the F4 AgentTool
// runner to build a deterministic prompt for a unit test.
func promptFromChild(p string) llm.Message {
	return llm.Message{Role: llm.RoleUser, Content: p}
}
