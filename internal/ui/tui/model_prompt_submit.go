package tui

import (
	"context"
	"fmt"
	"strings"
	"supercli/internal/ui/attachments"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/agent/planmode"
	"supercli/internal/llm"
	"supercli/internal/tools/mentions"
	"supercli/internal/tools/shellescape"
)

// startPrompt is the single foreground-run path used by both the composer and
// the persistent task queue. Keeping it centralized guarantees queued work has
// identical cancellation, mentions, plan-mode and persistence semantics.
func (m Model) startPrompt(text string) (tea.Model, tea.Cmd) {
	text = strings.TrimSpace(text)
	attachmentOnly := text == ""
	if text == "" {
		if len(m.pendingAttachments) == 0 {
			return m, nil
		}
		// UI language must not alter an automatically generated model prompt.
		text = textFor("en", "tui.model_prompt_submit.c0c3578958")
	}
	if isQuitCommand(text) {
		m.quitting = true
		return m, m.quitPhoneCmd()
	}
	// Bare "q"/"quit"/"exit" (no slash): show the exit tip
	// once, then treat further occurrences as regular input.
	if low := strings.ToLower(text); (low == "q" || low == "quit" || low == "exit") && !m.tipShown {
		m.tipShown = true
		m.appendLine(m.palette.InputHint.Render(m.tr("tui.model_prompt_submit.9fda47968f")))
		m.refreshTranscript()
		return m, nil
	}
	if cmd := ParseSlashCommand(text); cmd != nil {
		return m.dispatchSlashCommand(*cmd)
	}
	if shellescape.IsShellEscape(text) {
		return m.dispatchShellEscape(text)
	}
	if m.agent == nil {
		m.appendLine(m.marker.NoAgent())
		return m, nil
	}
	if err := m.refreshCodexAccounts(); err != nil {
		m.submittingDraft = text
		return m, func() tea.Msg { return runStartMsg{err: err, draft: text} }
	}
	if m.onRunStart != nil {
		m.onRunStart()
	}
	ctx, cancel := context.WithCancel(llm.WithOpenCodeSession(context.Background(), m.sessionID))
	ctx = llm.WithCallSink(ctx, m.sessionUsageSink())
	m.cancel.Arm(cancelRun, cancel)
	selected := append([]string(nil), m.pendingAttachments...)
	visible := text
	if attachmentOnly {
		visible = m.tr("tui.model_prompt_submit.c0c3578958")
	}
	if len(selected) > 0 {
		visible += "\n\n" + attachmentDisplay(selected, m.language)
	}
	m.chat.addUser("> " + visible)
	m.markTranscriptPresent()
	m.busy = true
	m.clearRetryState()
	m.submittingDraft = text
	if m.drafts != nil {
		m.drafts.Update(DraftSnapshot{SessionID: m.sessionID, Text: text, Attachments: selected})
	}
	m.resetCurrent()
	m.refreshTranscript()
	m.viewport.GotoBottom()
	home, planMode, ag := m.home, m.planMode, m.agent
	return m, func() tea.Msg {
		prompt := text
		remaining, mentionPaths := mentions.Parse(text)
		var mentionCount, mentionTokens int
		if len(mentionPaths) > 0 {
			ments := mentions.Resolve(home, mentionPaths, 0)
			prompt = mentions.FormatBlock(ments, remaining)
			mentionCount = len(mentionPaths)
			mentionTokens = mentions.TotalTokens(ments)
		}
		if len(selected) > 0 {
			target, ok := ag.(interface {
				SetNextUserAddon(string)
				SetNextUserImages([]llm.ImageRef)
			})
			if !ok {
				cancel()
				return runStartMsg{err: fmt.Errorf("%s", m.tr("tui.model_prompt_submit.ebdb3945cc")), draft: text}
			}
			staged, err := attachments.StagePicked(home, selected)
			if err != nil {
				cancel()
				return runStartMsg{err: err, draft: text}
			}
			addon, err := attachments.BuildAddon(home, staged)
			if err != nil {
				cancel()
				return runStartMsg{err: err, draft: text}
			}
			images, err := attachments.BuildImages(home, staged)
			if err != nil {
				cancel()
				return runStartMsg{err: err, draft: text}
			}
			if ctx.Err() != nil {
				return runStartMsg{err: ctx.Err(), draft: text}
			}
			target.SetNextUserAddon(addon)
			target.SetNextUserImages(images)
			defer func() { target.SetNextUserAddon(""); target.SetNextUserImages(nil) }()
			selected = staged
			prompt += "\n\n" + attachmentDisplay(staged)
		}
		runPrompt := prompt
		if planMode {
			runPrompt = planmode.WrapPrompt(prompt)
		}
		previousSeq := 0
		if len(selected) > 0 && m.sessionStore != nil {
			previousSeq, _ = m.sessionStore.LatestMessageSeq(ctx, m.sessionID, "user")
		}
		if err := ctx.Err(); err != nil {
			cancel()
			return runStartMsg{err: err, draft: text}
		}
		ch, err := ag.Run(ctx, runPrompt)
		if err != nil {
			cancel()
			return runStartMsg{err: err, draft: text}
		}
		warning := ""
		if len(selected) > 0 && m.sessionStore != nil {
			// Run committed the prompt synchronously, but its goroutine may already
			// have persisted a worker report (also user role) after it. The files
			// belong to the prompt, never to that report.
			seq, e := m.sessionStore.SentUserMessageSeq(ctx, m.sessionID, previousSeq)
			if e == nil && seq > previousSeq {
				e = m.sessionStore.SaveMessageAttachments(ctx, m.sessionID, seq, selected)
			} else if e == nil {
				e = fmt.Errorf("%s", m.tr("tui.model_prompt_submit.f320190a7d"))
			}
			if e != nil {
				warning = e.Error()
			}
		}
		return runStartMsg{ch: ch, mentionCount: mentionCount, mentionTokens: mentionTokens, attachmentsSent: len(selected) > 0, attachmentWarning: warning}
	}
}
