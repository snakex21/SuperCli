// Package tui is the Bubble Tea presentation layer. F25 replaces
// the raw transcript with a structured chat view (role-based
// colors), adds a status bar, inline event markers, a tool-
// name spinner, Ctrl+C run cancellation, and Wheel/PgUp/PgDn scrolling.
package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"supercli/internal/agent"
	"supercli/internal/llm"
)

func (m Model) View() string {
	if m.quitting {
		return m.tr("tui.model_view.8f2ae4ad05")
	}
	if m.mode == modeAsking && m.pendingAsk != nil && m.pendingAsk.Confirmation && m.pendingAsk.Approval != nil {
		return m.renderApprovalView()
	}
	if m.mode == modeAsking && m.pendingAsk != nil {
		return renderAskView(m.pendingAsk, m.width, m.height, m.language)
	}
	if m.mode == modeDoctor && m.doctorReport != nil {
		return m.renderDoctorView()
	}
	if m.mode == modeMenu && m.menu.kind == menuPhone {
		return m.renderPhoneView()
	}
	if m.mode == modeMenu {
		return m.renderMenuView()
	}
	// 1. Header chrome
	header := m.renderHeader()

	// 2. Chat area (scrollable)
	chatArea := m.viewport.View()
	if lines := m.workerPanelLines(); len(lines) > 0 {
		chatArea += "\n" + strings.Join(lines, "\n")
	}

	// 3. Separator line
	var b strings.Builder
	b.WriteString(m.rule())
	b.WriteString("\n")

	// 4. Status bar
	if m.busy {
		line := m.spinner.View() + " " + m.palette.InputHint.Render(m.tr("tui.model_view.2a7749f651"))
		if m.retryStatus != "" {
			line = m.spinner.View() + " " + m.palette.StatusPending.Render(m.retryStatus)
		}
		if m.toolProgress != "" {
			line += " " + m.palette.InputHint.Render("· "+m.toolProgress)
		}
		b.WriteString(truncateVisible(line, m.width) + "\n")
	}
	if m.dashboardFn != nil {
		if dashboard := m.renderDashboard(); dashboard != "" {
			b.WriteString(dashboard + "\n")
		}
	} else if m.statusFn != nil {
		if line := m.statusFn(); line != "" {
			fmt.Fprintf(&b, "%s\n", line)
		}
	}
	if m.dashboardFn == nil && m.runtimeHUD != "" {
		fmt.Fprintf(&b, "%s\n", m.palette.InputHint.Render(truncateVisible(m.runtimeHUD, m.width)))
	}

	if banner := m.renderHostPower(); banner != "" {
		b.WriteString(banner + "\n")
	}

	// 5. Autocomplete popup (above input line)
	acView := renderAutocompleteWithinHeight(&m.autocomp, m.width, m.autocompleteBudget(), m.palette, m.language)
	if acView != "" {
		b.WriteString(acView)
		b.WriteString("\n")
	}

	if len(m.pendingAttachments) > 0 {
		b.WriteString(m.palette.InputHint.Render(truncateVisible(attachmentDisplay(m.pendingAttachments, m.language)+m.tr("tui.model_view.3ab0177331"), m.width)) + "\n")
	}
	// 6. Input box + persistent key hints
	b.WriteString(m.renderInputBox())
	b.WriteString("\n")
	b.WriteString(m.renderHintLine())
	return m.fitMainFrame(header, chatArea, b.String())
}

// fitMainFrame joins the main screen and keeps it inside the terminal. The
// fixed chrome (header, rule, status, composer, hints) can need more rows
// than a tiny terminal has even with a one-row viewport; then the chat
// rows go first, then the header, then the chrome from the top, so the
// composer and hints stay on screen. Lines wider than the terminal (the
// composer border at 1-2 columns) are truncated.
func (m Model) fitMainFrame(header, chatArea, chrome string) string {
	frame := header + "\n" + chatArea + "\n" + chrome
	if m.width <= 0 || m.height <= 0 {
		return frame
	}
	headLines := strings.Split(header, "\n")
	chatLines := strings.Split(chatArea, "\n")
	chromeLines := strings.Split(chrome, "\n")
	excess := len(headLines) + len(chatLines) + len(chromeLines) - m.height
	if excess <= 0 && m.width > 4 { // the composer border only overflows at <= 4 columns
		return frame
	}
	if excess > 0 {
		drop := min(excess, len(chatLines))
		chatLines, excess = chatLines[drop:], excess-drop
	}
	if excess > 0 {
		drop := min(excess, len(headLines))
		headLines, excess = headLines[drop:], excess-drop
	}
	if excess > 0 {
		chromeLines = chromeLines[min(excess, len(chromeLines)):]
	}
	lines := append(append(headLines, chatLines...), chromeLines...)
	for i, line := range lines {
		if ansi.StringWidth(line) > m.width {
			lines[i] = truncateVisible(line, m.width)
		}
	}
	return strings.Join(lines, "\n")
}

// renderHeader draws the slim top bar:
//
//	✻ SuperCli 0.6.0 · <model>                    <mode>
func (m Model) renderHeader() string {
	width := m.width
	if width <= 0 {
		width = 80
	}
	mode := m.tr("tui.model_view.d010c6a7e3")
	if m.busy {
		mode = m.tr("tui.model_view.cc560c1f85")
	} else if m.mode == modeAsking {
		mode = m.tr("tui.model_view.f3fb2ec691")
	}
	if m.planMode {
		mode = m.tr("tui.model_view.7c4ba6a66c") + mode
	}
	model := m.tr("tui.model_view.be46ce0c28")
	if m.llm != nil {
		model = m.llm.Name()
		// Show the active reasoning-effort level next to the
		// model name, but only when the model actually supports
		// the parameter and a level is set ("" = provider
		// default → show nothing). Read at render time, so it
		// refreshes immediately after /reasoning, Ctrl+R, or a
		// model switch.
		state := llm.ProviderReasoningState(m.llm)
		if state.Effective != "" {
			model += " (" + m.reasoningLabel(state.Effective, state.ToggleOnly) + ")"
		}
		if state.Fast != nil && state.Fast.On {
			// Codex fast mode: faster, uses the usage limits faster.
			model += " ⚡" + m.tr("tui.fast.badge")
		}
	}
	name := "> SuperCli"
	if m.version != "" {
		name += " " + m.version
	}
	// Every segment inherits the bar background, so the header reads as one
	// raised strip instead of loose words (each segment resets its colours).
	bar := m.palette.Bar
	sep := m.palette.StatusSep.Inherit(bar).Render(" · ")
	left := bar.Render(" ") + m.palette.Header.Inherit(bar).Render(name) + sep + m.palette.HeaderDim.Inherit(bar).Render(model)
	right := m.palette.Success.Inherit(bar).Render(mode) + bar.Render(" ")
	if m.busy || m.mode == modeAsking || m.planMode {
		right = m.palette.HeaderMode.Inherit(bar).Render(mode) + bar.Render(" ")
	}
	if m.mode == modeAsking && !m.planMode {
		// The run waits for the user: pending (amber), not working.
		right = m.palette.StatusPending.Inherit(bar).Render(mode) + bar.Render(" ")
	}
	if m.backgroundAgents > 0 {
		// Running task{async:true} workers; their results wake the chat.
		right = m.palette.StatusPending.Inherit(bar).Render(fmt.Sprintf(m.tr("tui.status.background"), m.backgroundAgents)) + sep + right
	}
	if m.memoryOffFn != nil && m.memoryOffFn() {
		// Permanent, like the GUI chip. The badge belongs to the right-hand
		// group, so on a narrow terminal the model name is shortened first
		// and the badge stays visible.
		right = m.palette.HeaderMode.Inherit(bar).Render(m.tr("tui.status.memoryOff")) + sep + right
		if room := width - lipgloss.Width(right) - 1; lipgloss.Width(left) > room {
			left = truncateVisible(left, max(0, room))
		}
		if lipgloss.Width(right) >= width {
			// Tiny terminal: the badge alone, over the mode and the name.
			return truncateVisible(m.palette.HeaderMode.Inherit(bar).Render(m.tr("tui.status.memoryOff")), width)
		}
	}
	// The status on the right always stays: a long model name is shortened
	// first (visual QA: at 60 columns it pushed the ● status out).
	if room := width - lipgloss.Width(right) - 1; lipgloss.Width(left) > room && room > 0 {
		left = truncateVisible(left, room)
	}
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	line := left + bar.Render(strings.Repeat(" ", gap)) + right
	if lipgloss.Width(line) > width {
		return truncateVisible(line, width)
	}
	return line
}

// renderInputBox wraps the textarea in a rounded border that
// uses the accent color while focused and a faint border when
// blurred. Visual only — keybindings are unchanged.
func (m Model) renderInputBox() string {
	style := m.palette.InputBorderBlurred
	if m.input.Focused() {
		style = m.palette.InputBorderFocused
	}
	if m.width > 4 {
		style = style.Width(m.width - 4)
	}
	content := m.input.View()
	if m.renderCache == nil {
		return style.Render(content)
	}
	return m.renderCache.inputBox(style, m.palette.renderColors(), content)
}

func (m Model) rule() string {
	width := m.width
	if width <= 0 {
		width = 80
	}
	return m.palette.Rule.Render(strings.Repeat("─", width))
}

func (m Model) renderHintLine() string {
	if m.statusOverride != "" {
		return m.renderNotice(m.menuWidth())
	}
	if !m.viewport.AtBottom() {
		return m.palette.HeaderMode.Render(truncateVisible(m.tr("tui.model_view.5913460e19"), m.width))
	}
	if m.renderCache != nil {
		return m.cachedHintLine()
	}
	return m.renderDefaultHintLine()
}

func (m Model) renderDefaultHintLine() string {
	hints := []string{
		m.tr("tui.model_view.8aa47e642f"),
		m.tr("tui.model_view.6067c72033"), m.tr("tui.model_view.7ed24ce7cc"), m.tr("tui.model_view.0ed0cc347f"),
		m.tr("tui.model_view.0c363d2b22"), m.tr("tui.model_view.8adc2457b4"),
		m.tr("tui.model_view.ab21629046"), m.tr("tui.model_view.c08cd0239d"),
		m.tr("tui.model_view.8992f9364a"), m.tr("tui.model_view.924a43eed2"),
		m.tr("tui.model_view.63b8bb6f00"), m.tr("tui.model_view.538052fb13"),
		m.tr("tui.model_view.b5b7232926"),
	}
	line := strings.Join(hints, " · ")
	if m.width > 0 && lipgloss.Width(line) > m.width {
		line = m.tr("tui.model_view.ac95b92889")
	}
	if m.width > 0 && lipgloss.Width(line) > m.width {
		line = m.tr("tui.model_view.61df2d0a77")
	}
	if m.width > 0 {
		line = truncateHints(line, m.width)
	}
	return m.palette.InputHint.Render(line)
}

// truncateHints drops whole " · " hints from the end until the line fits,
// so a hint is never cut mid-word (visual QA at 60 columns).
func truncateHints(line string, width int) string {
	for lipgloss.Width(line) > width {
		cut := strings.LastIndex(line, " · ")
		if cut < 0 {
			return truncateVisible(line, width)
		}
		line = line[:cut]
	}
	return line
}

func truncateVisible(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}

// Fixed chrome is measured exactly; optional dashboard rows use only the space
// left after preserving the composer, hints and a useful slice of conversation.
func (m Model) chromeBaseHeight() int {
	// Header + separator + input borders + hints, plus textarea content.
	reserved := 5 + max(1, m.input.Height()) + len(m.workerPanelLines()) + visualLineCount(m.renderHostPower(), m.width)
	if len(m.pendingAttachments) > 0 {
		reserved++
	}
	if m.busy {
		reserved++
	}
	return reserved
}

func (m Model) chromeHeight() int {
	return m.chromeBaseHeight() + m.autocompleteHeight()
}

func (m Model) autocompleteBudget() int {
	if m.autocomp.kind == autocompNone {
		return 0
	}
	if m.height <= 0 {
		return -1
	}
	reserved := m.chromeBaseHeight()
	if m.dashboardFn == nil {
		if m.statusFn != nil {
			reserved += visualLineCount(m.statusFn(), m.width)
		}
		if m.runtimeHUD != "" {
			reserved++
		}
	}
	return max(0, m.height-reserved-1)
}

func (m Model) viewportHeight() int {
	if m.height <= 0 {
		return 20
	}
	reserved := m.chromeHeight()
	if m.dashboardFn != nil {
		reserved += m.dashboardHeight()
	} else if m.statusFn != nil {
		if s := m.statusFn(); s != "" {
			reserved += visualLineCount(s, m.width)
		}
	}
	if m.dashboardFn == nil && m.runtimeHUD != "" {
		reserved++
	}
	return max(1, m.height-reserved)
}

type contextReporter interface {
	ContextReport() agent.ContextReport
}

type turnBreakdownReporter interface {
	LastTurnBreakdown() (cached, evaluated, generated int, ok bool)
}

// refreshRuntimeHUD pays the O(history) context estimate once per completed
// turn, never per frame. The HUD is presentation-only and causes no model call.
func (m *Model) refreshRuntimeHUD() {
	reporter, ok := m.agent.(contextReporter)
	if !ok {
		return
	}
	report := reporter.ContextReport()
	used := report.RequestTokens
	if used <= 0 {
		used = report.EstimatedTokens + report.ToolSchemaTokens + report.CatalogTokens
	}
	m.runtimeContext = contextSnapshot{Used: used, Window: report.Window}
	parts := make([]string, 0, 3)
	if report.Window > 0 {
		pct := used * 100 / report.Window
		parts = append(parts, fmt.Sprintf(m.tr("tui.model_view.b2c0dcf233"), pct, compactTokens(used), compactTokens(report.Window)))
		threshold := report.CompactThreshold
		if threshold <= 0 {
			threshold = agent.AutoCompactThreshold(report.Window)
		}
		m.runtimeContext.CompactAt = (threshold*100 + report.Window/2) / report.Window
		parts = append(parts, fmt.Sprintf(m.tr("tui.model_view.b15499579b"), m.runtimeContext.CompactAt))
	}
	if breakdown, ok := m.agent.(turnBreakdownReporter); ok {
		cached, evaluated, _, set := breakdown.LastTurnBreakdown()
		if set && cached+evaluated > 0 {
			m.runtimeContext.Cached, m.runtimeContext.Evaluated = cached, evaluated
			m.runtimeContext.HasCache = true
			parts = append(parts, fmt.Sprintf(m.tr("tui.model_view.7feace1099"), cached*100/(cached+evaluated)))
		}
	}
	// Daily request count for the active endpoint (e.g. the OpenCode
	// Zen free tier's ~100/day). Keyed by endpoint, never by API key,
	// so keyless providers report exactly the same way.
	if baseURL := m.activeProviderBaseURL(); baseURL != "" {
		if n := llm.ProviderRequestsTodayFlexible(baseURL); n > 0 {
			m.runtimeContext.Requests = n
			parts = append(parts, m.plural("tui.model_view.49df76d0f1", n))
		}
	}
	m.runtimeHUD = strings.Join(parts, " · ")
	m.resizeViewport()
}

// activeProviderBaseURL resolves the configured base URL of the
// provider the session currently talks to. Empty when the manager is
// unavailable or the provider is unknown — the HUD simply omits the
// quota segment then.
func (m *Model) activeProviderBaseURL() string {
	if m.providerMgr == nil || m.activeProvider == "" {
		return ""
	}
	for _, p := range m.providerMgr.Configured() {
		if p.Name == m.activeProvider {
			return p.BaseURL
		}
	}
	return ""
}

func compactTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fm", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	}
	return fmt.Sprintf("%d", n)
}

// visualLineCount returns the number of terminal rows occupied by text after
// wrapping at width. It deliberately uses lipgloss.Width so ANSI styling does
// not make the height calculation drift from what Bubble Tea renders.
func visualLineCount(s string, width int) int {
	if s == "" {
		return 0
	}
	if width <= 0 {
		return len(strings.Split(s, "\n"))
	}
	total := 0
	for _, line := range strings.Split(s, "\n") {
		w := lipgloss.Width(line)
		rows := (w + width - 1) / width
		if rows < 1 {
			rows = 1
		}
		total += rows
	}
	return total
}

func (m Model) autocompleteHeight() int {
	return autocompleteHeightWithin(&m.autocomp, m.autocompleteBudget())
}

func welcome(opts Options, p Palette) string {
	return welcomeAtWidth(opts, p, 80)
}

func welcomeAtWidth(opts Options, p Palette, width int) string {
	return welcomeAtSize(opts, p, width, 0)
}

func welcomeAtSize(opts Options, p Palette, width, height int) string {
	language := normalizeLanguage(opts.Language)
	tr := func(key string) string { return textFor(language, key) }
	// Without a model the cards say "no model", as the header does.
	model := ""
	if opts.LLM != nil {
		model = opts.LLM.Name()
	}
	modelLine := func(maxWidth int) string {
		if model == "" {
			return p.StatusValue.Render(tr("tui.model_view.be46ce0c28"))
		}
		value := model
		if maxWidth > 0 {
			value = truncateVisible(model, maxWidth)
		}
		return p.Dim.Render(tr("tui.model_view.4e383de876")) + p.StatusValue.Render(value)
	}
	if width <= 0 {
		width = 80
	}
	// Size the empty state to its chat area, not the whole terminal. The
	// model already appears in the header; quick actions take priority.
	compact := func() string {
		modelWidth := width - lipgloss.Width(tr("tui.model_view.4e383de876"))
		if modelWidth < 8 {
			modelWidth = 8
		}
		lines := []string{
			p.PanelTitle.Render("> SuperCli") + " " + p.PanelMuted.Render(tr("tui.model_view.d0b3443b7e")),
			p.Bold.Render(tr("tui.model_view.6621249514")) + " " + p.Dim.Render(tr("tui.model_view.4098febb87")),
			modelLine(modelWidth),
			p.HeaderMode.Render("Tab") + p.Dim.Render(tr("tui.model_view.1b8bc93bc3")) + p.HeaderMode.Render("@") + p.Dim.Render(tr("tui.model_view.ff05c4eb5b")) + p.HeaderMode.Render("/") + p.Dim.Render(tr("tui.model_view.1a4939ac0b")),
		}
		for i := range lines {
			lines[i] = truncateVisible(lines[i], width)
		}
		if height > 0 && height < len(lines) {
			switch height {
			case 1:
				lines = lines[3:]
			case 2:
				lines = []string{lines[0], lines[3]}
			default:
				lines = []string{lines[0], lines[1], lines[3]}
			}
		}
		return strings.Join(lines, "\n")
	}
	if height > 0 && height < 14 {
		return compact()
	}
	cardWidth := (width - 7) / 2
	if cardWidth < 32 {
		cardWidth = 32
	}
	leftContent :=
		p.PanelTitle.Render("> SuperCli") + "\n" +
			p.PanelMuted.Render(tr("tui.model_view.670cf9649b")) + "\n\n" +
			p.Bold.Render(tr("tui.model_view.6621249514")) + "\n" +
			tr("tui.model_view.3b4d65ae64") + "\n\n" +
			modelLine(0)
	rightContent :=
		p.PanelTitle.Render(tr("tui.model_view.2adc964c08")) + "\n\n" +
			p.HeaderMode.Render("Tab") + p.Dim.Render(tr("tui.model_view.3b6d9c1440")) + "\n" +
			p.HeaderMode.Render("Enter") + p.Dim.Render(tr("tui.model_view.0255a03e43")) + "\n" +
			p.HeaderMode.Render("@") + p.Dim.Render(tr("tui.model_view.68a55a1101")) + "\n" +
			p.HeaderMode.Render("/") + p.Dim.Render(tr("tui.model_view.4c6e3ca7d5")) + "\n\n" +
			p.Dim.Render(tr("tui.model_view.00dac47b56"))
	left := p.Panel.Width(cardWidth).Render(leftContent)
	right := p.Panel.Width(cardWidth).Render(rightContent)
	// Side by side, both cards get the height of the taller one.
	if hl, hr := lipgloss.Height(left), lipgloss.Height(right); hl != hr {
		if hl < hr {
			left = p.Panel.Width(cardWidth).Render(leftContent + strings.Repeat("\n", hr-hl))
		} else {
			right = p.Panel.Width(cardWidth).Render(rightContent + strings.Repeat("\n", hl-hr))
		}
	}
	horizontal := lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)
	if lipgloss.Width(horizontal) <= width {
		if height > 0 && lipgloss.Height(horizontal) > height {
			return compact()
		}
		return horizontal
	}
	// Narrow terminals get the same cards stacked. Subtract the border
	// width so no line is clipped by the terminal's final column.
	stackWidth := width - 2
	if stackWidth < 32 {
		stackWidth = 32
	}
	left = p.Panel.Width(stackWidth).Render(leftContent)
	right = p.Panel.Width(stackWidth).Render(rightContent)
	vertical := lipgloss.JoinVertical(lipgloss.Left, left, right)
	if height > 0 && lipgloss.Height(vertical) > height {
		return compact()
	}
	return vertical
}
