package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"supercli/internal/agent"
	"supercli/internal/llm"
	"supercli/internal/storage/session"
	"supercli/internal/ui/attachments"
)

// The model projection belongs to the agent. The UI always reads the full
// persisted transcript, including reasoning and tools hidden from that projection.
type resumedTranscript struct {
	ID, Title    string
	Messages     []llm.Message
	ModelContext []llm.Message
	Discovered   []string
	Attachments  map[int][]string
	Seqs         []int
}

type resumeLoadedMsg struct {
	ctx        context.Context
	history    *resumedTranscript
	err        error
	queuedTask *session.QueuedTask
}

func (m Model) resumeConversation(id string) (tea.Model, tea.Cmd) {
	store := m.sessionStore
	if store == nil {
		return m, func() tea.Msg { return slashResultMsg{Err: fmt.Errorf("%s", m.tr("tui.model_resume.e1501e7a39"))} }
	}
	// busy adds the working row to the chrome; refit after flipping it so
	// the viewport leaves room for that row (as for slash commands).
	m.busy = true
	m.refreshTranscript()
	ctx, cancel := context.WithCancel(context.Background())
	m.resumeContext = ctx
	m.cancel.Arm(cancelRun, cancel)
	return m, func() tea.Msg {
		result := resumeLoadedMsg{ctx: ctx}
		sess, err := store.Get(id)
		if err != nil {
			result.err = err
			return result
		}
		if m.home != "" && sess.Cwd != "" {
			a, _ := filepath.Abs(m.home)
			b, _ := filepath.Abs(sess.Cwd)
			same := a == b
			if runtime.GOOS == "windows" {
				same = strings.EqualFold(a, b)
			}
			if !same {
				result.err = fmt.Errorf("%s: %s", m.tr("tui.model_resume.e6f938b0a0"), sess.Cwd)
				return result
			}
		}
		rows, err := store.ReadMessages(ctx, id)
		if err != nil {
			result.err = err
			return result
		}
		if len(rows) == 0 {
			result.err = fmt.Errorf("%s", m.tr("tui.model_resume.84e9b033a2"))
			return result
		}
		history := &resumedTranscript{ID: id, Title: sess.Title}
		for _, row := range rows {
			message, err := row.ToMessage()
			if err != nil {
				result.err = err
				return result
			}
			history.Messages = append(history.Messages, message)
			history.Seqs = append(history.Seqs, row.Seq)
		}
		history.Attachments, err = store.ReadMessageAttachmentsRange(ctx, id, 0, 0)
		if err != nil {
			result.err = err
			return result
		}
		history.ModelContext, err = store.ModelContextFromTranscript(ctx, id, history.Messages, history.Seqs)
		if err != nil {
			result.err = err
			return result
		}
		history.Discovered, err = store.ReadDiscoveredTools(ctx, id)
		if err != nil {
			result.err = err
			return result
		}
		if m.prepareResume != nil {
			if err = m.prepareResume(ctx, id); err != nil {
				result.err = err
				return result
			}
		}
		result.history = history
		return result
	}
}

func (m Model) finishResume(msg resumeLoadedMsg) (tea.Model, tea.Cmd) {
	// A cancelled or superseded load is read-only and cannot change the agent.
	if msg.ctx != m.resumeContext || msg.ctx.Err() != nil {
		return m, nil
	}
	m.resumeContext = nil
	err := msg.err
	h := msg.history
	if err == nil && h != nil {
		switch {
		case m.resumeSession != nil:
			if err = m.sessionStore.PreserveLegacyUsage(msg.ctx, h.ID); err != nil {
				break
			}
			err = m.resumeSession(msg.ctx, h.ID, h.ModelContext, h.Discovered)
			if err == nil {
				m.sessionID = h.ID
			}
		case m.commands["resume"] != nil:
			_, err = SafeWrap("resume", m.commands["resume"])(msg.ctx, h.ID)
		default:
			if loader, ok := m.agent.(interface{ LoadConversation([]llm.Message) }); ok {
				loader.LoadConversation(h.ModelContext)
			} else {
				err = fmt.Errorf("%s", m.tr("tui.model_resume.a512953b2a"))
			}
		}
	}
	m.busy = false
	m.cancel.Cancel()
	m.cancel.Disarm()
	if err != nil {
		m.appendLine(m.marker.Error(err))
		m.refreshTranscript()
	} else if h != nil {
		m.applyResumedTranscript(h)
		m.refreshRuntimeHUD()
	}
	m.syncInputHeight()
	m.input.Focus()
	if err == nil && h != nil && msg.queuedTask != nil {
		return m.startQueuedPrompt(*msg.queuedTask)
	}
	return m, nil
}

func (m *Model) applyResumedTranscript(h *resumedTranscript) {
	collapsed := m.chat.thinkingCollapsed
	hideSpeed := m.chat.hideGenerationSpeed
	m.chat = newChat(m.width, m.language)
	m.chat.thinkingCollapsed = collapsed
	m.chat.hideGenerationSpeed = hideSpeed
	m.chat.toolsExpanded = m.toolExpanded
	m.resetCurrent()
	m.hasTranscript = false
	m.workerViews = nil
	names := make(map[string]string)
	langs := make(map[string]string)
	for i, item := range h.Messages {
		if agent.IsLegacyCompactionSummary(item) {
			continue
		}
		text := transcriptMessageText(item)
		switch item.Role {
		case llm.RoleUser:
			if id, status, summary, ok := resumedWorkerReport(item, text); ok {
				// Worker reports reach the model as user-role turns; show them as
				// the live run did, never as the user's text or with any files.
				m.appendLine(fmt.Sprintf(m.tr("tui.model_events.0169a72b57"), id, status, summary))
				m.markTranscriptPresent()
				continue
			}
			// The stored prompt ends with the file names for the model. Show
			// them once, in the user's language, instead of the raw line.
			stripped, names := attachments.SplitTranscriptNames(text)
			if paths := h.Attachments[h.Seqs[i]]; len(paths) > 0 {
				names = paths
			}
			if len(names) > 0 {
				text = stripped
				if text != "" {
					text += "\n"
				}
				text += attachmentDisplay(names, m.language)
			}
			m.chat.addUser(text)
			m.markTranscriptPresent()
		case llm.RoleAssistant:
			if strings.TrimSpace(text) != "" {
				m.chat.addAssistant(text)
				m.markTranscriptPresent()
			}
			for _, tc := range item.ToolCalls {
				names[tc.ID] = tc.Name
				langs[tc.ID] = toolFileLang(tc.Name, string(tc.Arguments))
				m.appendLine(m.marker.ToolCall(tc.Name, string(tc.Arguments)))
			}
		case llm.RoleTool:
			name := names[item.ToolCallID]
			if name == "" {
				name = item.Name
			}
			if name == "" {
				name = "tool"
			}
			noteBackgroundCommands(text)
			m.chat.addToolResultLang(name, text, "", langs[item.ToolCallID])
			m.markTranscriptPresent()
		}
	}
	m.loadedSessionID = h.ID
	title := h.Title
	if strings.TrimSpace(title) == "" {
		title = h.ID
	}
	m.setStatus(m.tr("tui.model_resume.84f293d7d6")+title, true)
	m.refreshTranscript()
	m.viewport.GotoBottom()
}

// resumedWorkerReport recognises a host-authored worker report: explicit host
// provenance, or (for rows saved before it existed) a complete envelope at the
// start of a message that carries no human provenance.
func resumedWorkerReport(item llm.Message, text string) (id, status, summary string, ok bool) {
	src := strings.TrimSpace(text)
	if item.Name != llm.WorkerNotificationName && (llm.IsConversationUserTurn(item) || !strings.HasPrefix(src, "<task-notification>")) {
		return "", "", "", false
	}
	header, _, _ := strings.Cut(src, "<result>")
	tag := func(name string) string {
		_, rest, found := strings.Cut(header, "<"+name+">")
		if !found {
			return ""
		}
		value, _, closed := strings.Cut(rest, "</"+name+">")
		if !closed {
			return ""
		}
		return strings.Join(strings.Fields(value), " ")
	}
	id, status, summary = tag("task-id"), tag("status"), tag("summary")
	if id == "" && item.Name != llm.WorkerNotificationName {
		return "", "", "", false
	}
	if id == "" {
		id = "worker"
	}
	return id, status, summary, true
}

// Text parts and provider-native reasoning must not be flattened together.
func transcriptMessageText(item llm.Message) string {
	if len(item.Parts) == 0 {
		return item.Content
	}
	var b strings.Builder
	for _, part := range item.Parts {
		switch part.Type {
		case llm.PartTypeText:
			b.WriteString(part.Text)
		case llm.PartTypeReasoning:
			if part.Text != "" {
				b.WriteString("<thinking>")
				b.WriteString(part.Text)
				b.WriteString("</thinking>")
			}
		}
	}
	if b.Len() == 0 {
		return item.Content
	}
	return b.String()
}
