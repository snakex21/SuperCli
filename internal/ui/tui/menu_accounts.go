package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
)

// menu_accounts.go is the graphical front for the multi-account
// ChatGPT (Codex) auth that the /login, /logout and /accounts
// commands implement. The menu does NOT duplicate auth logic — it
// lists accounts via codexauth.ListAccounts and triggers the
// existing slash handlers, so there is one source of truth.

// accountRow is one line in the accounts menu: either a logged-in
// account or the trailing "add account" action.
type accountRow struct {
	label string // account label; "" for the add-action row
	email string // account email (from the token), "" if unknown
	plan  string // ChatGPT plan type, "" if unknown
	isAdd bool
}

// accountRows builds the menu rows: every logged-in account first
// (sorted, default first by ListAccounts order), then an
// "add account" action row.
func (m Model) accountRows() []accountRow {
	var rows []accountRow
	for _, label := range m.loggedInAccounts() {
		r := accountRow{label: label}
		// Best-effort: decode the account's email/plan from its
		// token so the user sees WHICH ChatGPT account this is, not
		// just the local label. Never hits the network.
		mgr := codexauth.NewManagerFor(m.dataDir, label, codexauth.Options{})
		if info, err := mgr.Account(); err == nil && info.LoggedIn {
			r.email = info.Email
			r.plan = info.PlanType
		}
		rows = append(rows, r)
	}
	rows = append(rows, accountRow{isAdd: true})
	return rows
}

// loggedInAccounts returns the labels of accounts with usable
// tokens on disk, default first. Empty when nobody is logged in.
func (m Model) loggedInAccounts() []string {
	labels, err := codexauth.ListAccounts(m.dataDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, label := range labels {
		mgr := codexauth.NewManagerFor(m.dataDir, label, codexauth.Options{})
		if mgr.LoggedIn() {
			out = append(out, label)
		}
	}
	return out
}

// accountsMenuEnter handles Enter in the accounts menu: on the
// add-action row it starts a login (default account if none exists
// yet, otherwise a prompt for a label); on an account row it opens
// observed Codex limits (use 'd' to log out — see menuAccountsKey).
func (m Model) accountsMenuEnter() (tea.Model, tea.Cmd) {
	rows := m.accountRows()
	if len(rows) == 0 {
		return m, nil
	}
	row := rows[minInt(m.menu.cursor, len(rows)-1)]
	if !row.isAdd {
		return m.openCodexUsageMenu()
	}
	// Add account: first account uses the default (bare /login);
	// subsequent ones go through the labelled login form.
	if len(m.loggedInAccounts()) == 0 {
		next, _ := m.closeMenu()
		return next.(Model).dispatchSlashCommand(SlashCommand{Name: "login"})
	}
	// Reuse the provider form as a single-field label prompt.
	m.enterMenu(interactiveMenu{kind: menuAccountLabel, form: []string{""}, formAt: 0})
	return m, nil
}

// menuAccountsKey handles non-Enter keys in the accounts menu.
// 'd' logs out the account under the cursor (never the add row).
func (m Model) menuAccountsKey(key string) (tea.Model, tea.Cmd, bool) {
	if m.menu.kind != menuAccounts {
		return m, nil, false
	}
	if key != "d" && key != "D" && key != "delete" {
		return m, nil, false
	}
	rows := m.accountRows()
	if len(rows) == 0 {
		return m, nil, false
	}
	row := rows[minInt(m.menu.cursor, len(rows)-1)]
	if row.isAdd {
		return m, nil, false
	}
	next, _ := m.closeMenu()
	mm := next.(Model)
	model, cmd := mm.dispatchSlashCommand(SlashCommand{Name: "logout", Args: row.label})
	return model, cmd, true
}

// renderAccountsMenu draws the accounts list inside a bordered
// panel: live accounts with a green check, the add-action row in
// accent, and a round-robin status footer.
func (m Model) renderAccountsMenu() string {
	rows := m.accountRows()
	nAccts := len(rows) - 1 // minus the add row
	width := maxInt(24, m.menuWidth()-6)

	var body strings.Builder
	title := m.palette.PanelTitle.Render(m.tr("tui.menu_accounts.4c505d7ed8"))
	body.WriteString(title + "\n")
	body.WriteString(m.palette.Dim.Render(m.tr("tui.menu_accounts.29e4706912")) + "\n\n")

	start, end := 0, len(rows)
	if m.height > 0 {
		start, end = menuWindow(len(rows), m.menu.cursor, m.height-7)
	}
	for i := start; i < end; i++ {
		r := rows[i]
		selected := i == m.menu.cursor
		cursor := "  "
		if selected {
			cursor = m.palette.HeaderMode.Render("> ")
		}

		var line string
		if r.isAdd {
			label := m.tr("tui.menu_accounts.762b022ef6")
			if selected {
				line = m.palette.HeaderMode.Render(label)
			} else {
				line = m.palette.Marker.Render(label)
			}
		} else {
			name := r.label
			// Show WHICH ChatGPT account this label maps to:
			// email (and plan) decoded from the token. Falls back
			// gracefully when the token has no email claim.
			detail := ""
			if r.email != "" {
				detail = r.email
			}
			if r.plan != "" {
				if detail != "" {
					detail += " · "
				}
				detail += r.plan
			}
			if detail != "" {
				detail = "  (" + detail + ")"
			}
			line = truncateText("[on] "+name+detail, width-2)
			if selected {
				line = m.palette.HeaderMode.Render(line)
			} else {
				line = m.palette.Bold.Render(line)
			}
		}
		body.WriteString(cursor + line + "\n")
	}

	// Round-robin status footer.
	body.WriteString("\n")
	switch {
	case nAccts >= 2:
		body.WriteString(m.palette.Success.Render(truncateText(m.plural("tui.accounts.9655052ff3", nAccts), width)))
	case nAccts == 1:
		body.WriteString(m.palette.Dim.Render(truncateText(m.tr("tui.menu_accounts.f7a697ac2d"), width)))
	default:
		body.WriteString(m.palette.Dim.Render(m.tr("tui.menu_accounts.ea033c0bc1")))
	}
	body.WriteString(m.renderClaudeAccountsSection(width))

	// The card spans the frame like the other menu pages.
	panel := m.palette.renderColors().renderer.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorderUI).
		Padding(0, 2).
		Width(maxInt(24, m.menuWidth()-2)).
		Render(body.String())

	hint := m.palette.InputHint.Render(truncateText(m.tr("acct.usage.accountsHint")+" · Del "+lowerFirst(m.tr("acct.delete")), m.menuWidth()))
	return panel + "\n" + hint
}

// claudeAccountLine is one saved Claude account in the accounts menu.
type claudeAccountLine struct {
	label, email     string
	loggedIn, active bool
	expired          bool
}

// claudeAccountLines lists the saved Claude accounts (default first) and
// which one is active, i.e. used for Claude requests. Local files only.
func claudeAccountLines(dataDir string) []claudeAccountLine {
	if dataDir == "" {
		return nil
	}
	labels, err := claudeauth.ListAccounts(dataDir)
	if err != nil || len(labels) == 0 {
		return nil
	}
	active := claudeauth.ActiveAccount(dataDir)
	out := make([]claudeAccountLine, 0, len(labels))
	for _, label := range labels {
		mgr := claudeauth.NewManagerFor(dataDir, label, claudeauth.Options{})
		out = append(out, claudeAccountLine{label: label, email: mgr.Email(), loggedIn: mgr.LoggedIn(),
			expired: mgr.SessionExpired(), active: label == active})
	}
	return out
}

// renderClaudeAccountsSection: the Claude accounts below the ChatGPT ones,
// read-only, with the active account marked. They are not menu rows (the
// cursor and Enter/d keep acting on ChatGPT accounts only); several Claude
// accounts are switched and added in the GUI Accounts panel, and the TUI's
// /login claude, /logout claude and usage tabs act on the active one.
func (m Model) renderClaudeAccountsSection(width int) string {
	lines := claudeAccountLines(m.dataDir)
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n" + m.palette.PanelTitle.Render(m.tr("acct.claudeTitle")) + "\n")
	for _, l := range lines {
		state := "[on] "
		switch {
		case l.expired:
			state = "[!] "
		case !l.loggedIn:
			state = "[off] "
		}
		name := l.label
		if l.email != "" {
			name += "  (" + l.email + ")"
		}
		line := "  " + state + name
		if l.active {
			line += "  · " + m.tr("acct.active")
			b.WriteString(m.palette.Success.Render(truncateText(line, width)) + "\n")
			continue
		}
		b.WriteString(m.palette.Dim.Render(truncateText(line, width)) + "\n")
	}
	if len(lines) > 1 {
		b.WriteString(m.palette.Dim.Render(truncateText(m.tr("tui.accounts.claudeHint"), width)))
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderAccountLabelMenu draws the single-field prompt for naming a
// new account before login, in a bordered panel.
func (m Model) renderAccountLabelMenu() string {
	label := ""
	if len(m.menu.form) > 0 {
		label = m.menu.form[0]
	}
	var body strings.Builder
	body.WriteString(m.palette.PanelTitle.Render(m.tr("tui.menu_accounts.d5fc89e4cb")) + "\n\n")
	field := m.palette.HeaderMode.Render(" " + label + "▌ ")
	body.WriteString(m.tr("tui.menu_accounts.1aca80e8b5") + "  " + field + "\n\n")
	body.WriteString(m.palette.Dim.Render(m.tr("tui.menu_accounts.393e7ffde5")))

	panel := m.palette.renderColors().renderer.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorAccent).
		Padding(0, 2).
		Render(body.String())

	hint := m.palette.InputHint.Render(m.tr("tui.menu_accounts.4d8bddecc0"))
	return panel + "\n" + hint
}

// accountLabelKey handles typing/Enter/backspace in the label
// prompt. Returns handled=false for keys it does not consume.
func (m Model) accountLabelKey(key string) (tea.Model, tea.Cmd, bool) {
	if m.menu.kind != menuAccountLabel {
		return m, nil, false
	}
	switch key {
	case "enter":
		label := ""
		if len(m.menu.form) > 0 {
			label = strings.TrimSpace(m.menu.form[0])
		}
		if label == "" {
			return m, nil, true // ignore empty submit
		}
		next, _ := m.closeMenu()
		mm := next.(Model)
		model, cmd := mm.dispatchSlashCommand(SlashCommand{Name: "login", Args: label})
		return model, cmd, true
	case "backspace":
		if len(m.menu.form) > 0 && len(m.menu.form[0]) > 0 {
			r := []rune(m.menu.form[0])
			m.menu.form[0] = string(r[:len(r)-1])
		}
		return m, nil, true
	default:
		// Single printable character → append to the label.
		if len(key) == 1 && key[0] >= 0x20 && key[0] < 0x7f {
			if len(m.menu.form) == 0 {
				m.menu.form = []string{""}
			}
			m.menu.form[0] += key
			return m, nil, true
		}
	}
	return m, nil, false
}

// lowerFirst lowercases the first letter of a catalog label used inside a
// key hint ("Del delete account"), matching the other hints.
func lowerFirst(s string) string {
	for i, r := range s {
		return string(unicode.ToLower(r)) + s[i+utf8.RuneLen(r):]
	}
	return s
}
