// Package tui is the Bubble Tea presentation layer. F25 replaces
// the raw transcript with a structured chat view (role-based
// colors), adds a status bar, inline event markers, a tool-
// name spinner, Ctrl+C run cancellation, and PgUp/PgDn scrolling.
package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/agent"
	"supercli/internal/llm"
)

func (m Model) handleAgentEvent(ev agent.Event) (tea.Model, tea.Cmd) {
	if endsRetryWait(ev) {
		m.clearRetryState()
	}
	switch e := ev.(type) {
	case agent.MessageEvent:
		first := m.current == "" || m.reasoningOpen
		m.closeReasoning()
		m.appendStreamText(e.Text)
		m.responseLen += len(e.Text)
		m.refreshStreamTranscript(first)
		return m, m.waitForNextEvent()
	case agent.ReasoningEvent:
		first := m.current == "" || !m.reasoningOpen
		if e.Text != "" {
			m.appendReasoningText(e.Text)
			m.responseLen += len(e.Text)
		}
		m.refreshStreamTranscript(first)
		return m, m.waitForNextEvent()
	case agent.ToolCallEvent:
		m.flushCurrent()
		m.lastToolName = e.Name
		if m.toolNames == nil {
			m.toolNames = make(map[string]string)
		}
		m.toolNames[e.ID] = e.Name
		if lang := toolFileLang(e.Name, e.Args); lang != "" {
			if m.toolLangs == nil {
				m.toolLangs = make(map[string]string)
			}
			m.toolLangs[e.ID] = lang
		}
		m.toolActivity.call(e.Name, e.Args)
		line := m.marker.ToolCall(e.Name, e.Args)
		m.appendLine(line)
		m.refreshTranscript()
		return m, m.waitForNextEvent()
	case agent.ToolResultEvent:
		m.toolProgress = ""
		for _, image := range e.Images {
			if image.Path != "" {
				e.Output += "\nImage: " + image.Path
			}
		}
		name := m.toolNames[e.ID]
		if name == "" {
			name = m.lastToolName
		}
		delete(m.toolNames, e.ID)
		noteBackgroundCommands(e.Output)
		lang := m.toolLangs[e.ID]
		delete(m.toolLangs, e.ID)
		if e.Err != nil {
			m.toolActivity.errors++
			m.chat.addToolResult(name, e.Output, e.Err.Error())
		} else {
			m.chat.addToolResultLang(name, e.Output, "", lang)
		}
		m.markTranscriptPresent()
		m.refreshTranscript()
		return m, m.waitForNextEvent()
	case agent.DoneEvent:
		// Save response text before flush for token estimation.
		responseText := m.current
		m.flushCurrent()
		in, out := e.Usage.Input, e.Usage.Output
		estimated := false
		if in == 0 && out == 0 && len(responseText) > 0 {
			// Provider didn't report usage (e.g. LM Studio).
			// Use tiktoken-go for GPT models, chars/3 for Qwen/Llama,
			// chars/4 as universal fallback.
			modelName := ""
			if m.llm != nil {
				modelName = m.llm.Name()
			}
			out, estimated = llm.CountTokensEstimate(responseText, modelName)
			in = out / 2 // rough input estimate
			if in == 0 {
				in = 1
			}
		}
		if m.toolActivity.calls > 0 {
			m.chat.addSystem(m.marker.ToolActivity(m.toolActivity.calls, m.toolActivity.errors, m.toolActivity.repeats, m.toolActivity.byName))
		}
		m.chat.addCompletion(m.marker.DoneEst(in, out, estimated), e.GenerationTokensPerSecond())
		m.refreshRuntimeHUD()
		m.markTranscriptPresent()
		m.refreshTranscript()
		return m, m.waitForRunClose()
	case agent.ErrorEvent:
		m.flushCurrent()
		if m.toolActivity.calls > 0 {
			m.chat.addSystem(m.marker.ToolActivity(m.toolActivity.calls, m.toolActivity.errors, m.toolActivity.repeats, m.toolActivity.byName))
		}
		err := e.Err
		// A4: a retired/unknown model returns a raw provider
		// error. Surface it as an actionable message instead —
		// and never touch the model registry, so the /model
		// picker keeps working after the failure.
		if isModelUnavailableErr(err) {
			name := m.tr("tui.model_events.18be318fc4")
			if m.llm != nil {
				name = m.llm.Name()
			}
			err = fmt.Errorf(m.tr("tui.model_events.cf8461d7e0"), name, e.Err)
		}
		m.chat.addSystem(m.marker.Error(err))
		m.markTranscriptPresent()
		m.refreshTranscript()
		return m, m.waitForRunClose()
	case agent.DraftUsedEvent:
		line := m.marker.Draft(e.DraftModel, e.VerifierModel, e.Savings, e.Decision)
		m.appendLine(line)
		m.markTranscriptPresent()
		return m, m.waitForNextEvent()
	case agent.AutoCompactEvent:
		line := m.plural("tui.model_events.b27e411e40",
			e.Removed, e.Reason, e.Estimated, e.Window, e.Threshold, e.ThresholdSource, e.EstimateSource, e.WindowSource)
		m.appendLine(line)
		m.markTranscriptPresent()
		return m, m.waitForNextEvent()
	case agent.ToolResultsPrunedEvent:
		line := m.plural("tui.model_events.a1e963e2a3",
			e.Pruned, e.Reclaimed, e.Estimated, e.Window, e.Threshold, e.ThresholdSource)
		m.appendLine(line)
		m.markTranscriptPresent()
		return m, m.waitForNextEvent()
	case agent.MessagesHiddenEvent:
		line := m.marker.ContextHid(e.Count, e.Reason)
		m.appendLine(line)
		m.markTranscriptPresent()
		return m, m.waitForNextEvent()
	case agent.ConsultEvent:
		if e.AllFailed {
			m.appendLine(m.marker.CouncilAllFailed())
			return m, m.waitForNextEvent()
		}
		m.appendLine(m.marker.Council(e.CandidateCount, e.WinnerProvider, e.Reason))
		m.appendLine(m.marker.CouncilQuestion(e.Question))
		return m, m.waitForNextEvent()
	case agent.ToolProgressEvent:
		// Live tool progress (e.g. MCP notifications/progress): status line
		// only, never appended to the transcript.
		m.toolProgress = ""
		if e.Text != "" {
			name := m.toolNames[e.ID]
			if name == "" {
				name = m.lastToolName
			}
			m.toolProgress = toolLabel(m.language, name) + " · " + e.Text
		}
		return m, m.waitForNextEvent()
	case agent.WorkerProgressEvent:
		m.updateWorkerView(e)
		prefix := fmt.Sprintf("[%s · %s] ", workerDisplayName(e.TaskID, m.language), e.Agent)
		switch e.Kind {
		case "started":
			label := m.tr("tui.model_events.cb04073e57")
			if e.Run > 1 {
				label = m.tr("tui.model_events.0dec6069d5")
			}
			m.appendLine(prefix + label + ": " + compactWorkerText(e.Prompt, 160))
		case "tool_call":
			m.markTranscriptPresent()
		case "tool_result":
			noteBackgroundCommands(e.Output)
			if e.Err != "" {
				m.appendLine(prefix + m.marker.ToolResultErr(e.Tool, e.Err))
			}
		case "steering_delivered":
			m.appendLine(prefix + toolLabel(m.language, "send_message") + " · " + m.tr("tui.model_workers.a4c3ed04a9") + ": " + compactWorkerText(e.Prompt, 160))
		case "steering_rejected":
			m.appendLine(prefix + m.marker.ToolResultErr("send_message", e.Err))
		case "finished":
			m.appendLine(prefix + e.Status)
		}
		m.refreshTranscript()
		return m, m.waitForNextEvent()
	case agent.WorkerNotificationEvent:
		m.updateWorkerView(agent.WorkerProgressEvent{TaskID: e.TaskID, Agent: e.Agent, Kind: "finished", Status: e.Status, Run: e.Run})
		line := fmt.Sprintf(m.tr("tui.model_events.0169a72b57"), e.TaskID, e.Status, e.Summary)
		m.appendLine(line)
		m.markTranscriptPresent()
		return m, m.waitForNextEvent()
	case agent.NetworkWaitEvent:
		if e.Waiting {
			m.appendLine("[" + m.localizeNotice("No connection to the model — waiting for the network…") + "]")
		} else {
			m.appendLine("[" + m.localizeNotice("Connection restored.") + "]")
		}
		return m, m.waitForNextEvent()
	case agent.StreamDiscardEvent:
		// The broken stream's text is repeated by the retried request.
		m.appendLine("[" + m.localizeNotice("Connection lost mid-answer; the answer is repeated below.") + "]")
		return m, m.waitForNextEvent()
	case agent.NoticeEvent:
		// Provider status (e.g. rate-limit retry wait) — show it so
		// the user knows the run is waiting, not hung.
		localized := m.localizeNotice(e.Text)
		line := fmt.Sprintf("[%s]", localized)
		if !isRetryNotice(e.Text) {
			m.appendLine(line)
			return m, m.waitForNextEvent()
		}
		// One outage = one live transcript row: a retry notice that
		// follows the previous one directly replaces it in place, and
		// the busy row shows the current retry state.
		m.retryStatus = localized
		if m.retryRow == 0 || !m.chat.replaceSystemAt(m.retryRow-1, line) {
			m.appendLine(line)
			m.retryRow = len(m.chat.msgs)
		}
		m.markTranscriptPresent()
		return m, m.waitForNextEvent()
	}
	return m, m.waitForNextEvent()
}

// refreshTranscript rewrites the viewport with the colored chat
// and the streaming current text with optional spinner.
func (m *Model) refreshTranscript() {
	// Sync the chat's streaming text with the model's current.
	m.chat.current = m.current
	if m.chat.toolsExpanded != m.toolExpanded {
		m.chat.toolsExpanded = m.toolExpanded
		m.chat.completedDirty = true
	}
	spinnerView := m.streamSpinner()
	follow := m.viewport.AtBottom()
	m.resizeViewport()
	content := m.chat.renderWithSpinner(m.palette, spinnerView)
	m.setViewportContent(content)
	m.renderedCurrent = m.current
	m.renderedSpinner = spinnerView
	m.streamPaintAt = time.Now()
	if follow {
		m.viewport.GotoBottom()
	}
}

func (m *Model) flushCurrent() {
	m.closeReasoning()
	if m.current != "" {
		m.chat.addAssistant(m.current)
		m.markTranscriptPresent()
		m.resetCurrent()
	}
}

// appendLine adds a system-level message to the canonical chat.
// endsRetryWait reports whether the main run produced output again (or
// ended), which closes the current retry/backoff outage.
func endsRetryWait(ev agent.Event) bool {
	switch ev.(type) {
	case agent.MessageEvent, agent.ReasoningEvent, agent.ToolCallEvent, agent.ToolResultEvent, agent.DoneEvent, agent.ErrorEvent:
		return true
	}
	return false
}

func (m *Model) clearRetryState() {
	m.retryStatus = ""
	m.retryRow = 0
}

func (m *Model) appendLine(line string) {
	m.chat.addSystem(line)
	m.markTranscriptPresent()
}

// Every legacy append included a newline, including an empty line. Preserve
// that presence condition without storing a second raw transcript.
func (m *Model) markTranscriptPresent() {
	m.hasTranscript = true
}

// View renders the current state. When the user is being
// asked a question, the ask UI takes over the full screen.
//
// Layout (top to bottom):
//   - chat area (scrollable viewport)
//   - separator line (dim)
//   - status bar (credits, goal, model)
//   - input line ( "> " prompt + text input)

func compactWorkerText(text string, limit int) string {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return string(runes)
}
