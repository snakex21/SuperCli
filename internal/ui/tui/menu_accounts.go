package tui

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
	"supercli/internal/account/rotation"
	"supercli/internal/llm"
)

// menu_accounts.go is the /accounts menu, the TUI counterpart of the GUI
// Accounts panel: the saved ChatGPT (Codex) and Claude accounts with their
// place in the request rotation. Accounts are added (browser sign-in into a
// new label), switched off or back on (rotation.SetExcluded), signed in
// again and removed in place; see menu_accounts_actions.go.

// accountRow is one selectable line in the accounts menu: a saved ChatGPT
// (provider rotation.Codex) or Claude (rotation.Claude) account, or that
// provider's trailing "add account" action.
type accountRow struct {
	provider string // rotation.Codex or rotation.Claude
	label    string // account label; "" for an add-action row
	email    string // account email (from the token), "" if unknown
	plan     string // ChatGPT plan type, "" if unknown
	// state: "rotation", "limited" (until, when known), "reauth" (needs a
	// new sign-in) or "excluded" (switched off by the user).
	state string
	until time.Time
	isAdd bool
}

// accountRows builds the menu rows in the GUI's Konta order: the saved
// Claude accounts and their add action, then the signed-in ChatGPT accounts
// (default first) and theirs.
// Every signed-in account of a provider is used in rotation unless switched
// off. Local files and process-wide cooldowns only; never the network.
func (m Model) accountRows() []accountRow {
	var rows []accountRow
	for _, l := range claudeAccountLines(m.dataDir, time.Now()) {
		rows = append(rows, accountRow{provider: rotation.Claude, label: l.label, email: l.email, state: l.state, until: l.until})
	}
	rows = append(rows, accountRow{provider: rotation.Claude, isAdd: true})
	excluded := rotation.Excluded(m.dataDir, rotation.Codex)
	for _, label := range m.loggedInAccounts() {
		r := accountRow{provider: rotation.Codex, label: label, state: "rotation"}
		if excluded[label] {
			r.state = "excluded"
		}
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
	return append(rows, accountRow{provider: rotation.Codex, isAdd: true})
}

// selectedAccountRow is the row under the cursor.
func (m Model) selectedAccountRow() (accountRow, bool) {
	rows := m.accountRows()
	if len(rows) == 0 {
		return accountRow{}, false
	}
	return rows[minInt(maxInt(m.menu.cursor, 0), len(rows)-1)], true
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

// accountsMenuEnter handles Enter in the accounts menu: an add row signs a
// NEW account in (in place, with a pending state), a ChatGPT account opens
// its observed limits and an expired Claude account signs in again.
func (m Model) accountsMenuEnter() (tea.Model, tea.Cmd) {
	row, ok := m.selectedAccountRow()
	if !ok || m.accounts.login != nil {
		return m, nil
	}
	switch {
	case row.isAdd:
		return m.beginAccountLogin(row.provider, "")
	case row.provider == rotation.Codex:
		return m.openCodexUsageMenu()
	case row.state == "reauth":
		return m.beginAccountLogin(row.provider, row.label)
	}
	return m, nil
}

// menuAccountsKey handles the action keys of the accounts menu. While a
// sign-in is pending only Esc (cancel) and the arrows act; while a removal
// waits for confirmation only y/Enter (remove) and n/Esc (keep) do.
func (m Model) menuAccountsKey(key string) (tea.Model, tea.Cmd, bool) {
	if m.menu.kind != menuAccounts {
		return m, nil, false
	}
	lower := strings.ToLower(key)
	if m.accounts.confirm != nil {
		switch lower {
		case "y", "enter":
			return m.removeConfirmedAccount()
		case "n", "esc":
			m.accounts.confirm = nil
			return m, nil, true
		}
		return m, nil, true
	}
	if m.accounts.login != nil {
		switch lower {
		case "esc", "c":
			m.accounts.login.cancel()
			return m, nil, true
		case "up", "down", "k", "j":
			return m, nil, false
		}
		return m, nil, true // no other action while the browser sign-in runs
	}
	row, ok := m.selectedAccountRow()
	switch lower {
	case "enter":
		mm, cmd := m.accountsMenuEnter()
		return mm, cmd, true
	case " ", "space", "x":
		if !ok || row.isAdd {
			return m, nil, true
		}
		off := row.state != "excluded"
		if err := rotation.SetExcluded(m.dataDir, row.provider, row.label, off); err != nil {
			m.accounts.notice, m.accounts.noticeErr = err.Error(), true
			return m, nil, true
		}
		m.accounts.notice = ""
		m.codexAccountsChanged = true
		return m, nil, true
	case "l":
		if ok && row.provider == rotation.Claude && row.state == "reauth" {
			mm, cmd := m.beginAccountLogin(row.provider, row.label)
			return mm, cmd, true
		}
		return m, nil, true
	case "d", "delete":
		if !ok || row.isAdd {
			return m, nil, false
		}
		r := row
		m.accounts.confirm = &r
		m.accounts.notice = ""
		return m, nil, true
	}
	return m, nil, false
}

// accountDisplayName is "ChatGPT label" / "Claude label (email)" for status
// lines.
func accountDisplayName(provider, label, email string) string {
	name := "ChatGPT " + label
	if provider == rotation.Claude {
		name = "Claude " + label
	}
	if email != "" {
		name += " (" + email + ")"
	}
	return name
}

// renderAccountsMenu draws both providers' accounts inside a bordered
// panel: each account with its rotation state, the add-action rows in
// accent, the pending sign-in / removal question / last result, and a key
// hint. It re-renders in place from local state on every frame.
func (m Model) renderAccountsMenu() string {
	rows := m.accountRows()
	nAccts := 0
	for _, r := range rows {
		if r.provider == rotation.Codex && !r.isAdd {
			nAccts++
		}
	}
	width := maxInt(24, m.menuWidth()-6)
	now := time.Now()

	var body strings.Builder
	body.WriteString(m.palette.PanelTitle.Render(m.tr("tui.menu_navigation.8a7c8b67fe")) + "\n")

	start, end := 0, len(rows)
	if m.height > 0 {
		start, end = menuWindow(len(rows), m.menu.cursor, m.height-14)
	}
	for i := start; i < end; i++ {
		r := rows[i]
		if r.provider == rotation.Claude && (i == start || rows[i-1].provider != rotation.Claude) {
			body.WriteString("\n" + m.palette.PanelTitle.Render(m.tr("acct.claudeTitle")) + "\n")
		}
		if r.provider == rotation.Codex && (i == start || rows[i-1].provider != rotation.Codex) {
			body.WriteString("\n" + m.palette.PanelTitle.Render(m.tr("tui.menu_accounts.4c505d7ed8")) + "\n")
			body.WriteString(m.palette.Dim.Render(truncateText(m.tr("tui.menu_accounts.29e4706912"), width)) + "\n")
		}
		selected := i == m.menu.cursor
		cursor := "  "
		if selected {
			cursor = m.palette.HeaderMode.Render("> ")
		}
		body.WriteString(cursor + m.renderAccountRow(r, selected, width, now) + "\n")
		if r.provider == rotation.Codex && r.isAdd {
			// Round-robin status of the ChatGPT accounts.
			switch {
			case nAccts >= 2:
				body.WriteString(m.palette.Success.Render(truncateText(m.plural("tui.accounts.9655052ff3", nAccts), width)) + "\n")
			case nAccts == 1:
				body.WriteString(m.palette.Dim.Render(truncateText(m.tr("tui.menu_accounts.f7a697ac2d"), width)) + "\n")
			default:
				body.WriteString(m.palette.Dim.Render(truncateText(m.tr("tui.menu_accounts.ea033c0bc1"), width)) + "\n")
			}
		}
	}
	body.WriteString("\n" + m.palette.Dim.Render(truncateText(m.tr("tui.accounts.rotationHint"), width)))
	if status := m.accountsStatusLine(width); status != "" {
		body.WriteString("\n\n" + status)
	}

	// The card spans the frame like the other menu pages.
	panel := m.palette.renderColors().renderer.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorderUI).
		Padding(0, 2).
		Width(maxInt(24, m.menuWidth()-2)).
		Render(body.String())

	hint := m.tr("tui.accounts.keysHint")
	switch {
	case m.accounts.confirm != nil:
		hint = m.tr("tui.accounts.confirmHint")
	case m.accounts.login != nil:
		hint = m.tr("tui.accounts.pendingHint")
	}
	return panel + "\n" + m.palette.InputHint.Render(truncateText(hint, m.menuWidth()))
}

// renderAccountRow is one account or add-action line.
func (m Model) renderAccountRow(r accountRow, selected bool, width int, now time.Time) string {
	if r.isAdd {
		label := m.tr("tui.accounts.addChatGPT")
		if r.provider == rotation.Claude {
			label = m.tr("tui.accounts.addClaude")
		}
		if selected {
			return m.palette.HeaderMode.Render(label)
		}
		return m.palette.Marker.Render(label)
	}
	mark := "[on] "
	switch r.state {
	case "reauth":
		mark = "[!] "
	case "limited":
		mark = "[~] "
	case "excluded":
		mark = "[off] "
	}
	// Show WHICH account this label maps to: email (and plan) decoded
	// from the token.
	detail := r.email
	if r.plan != "" {
		if detail != "" {
			detail += " · "
		}
		detail += r.plan
	}
	name := r.label
	if detail != "" {
		name += "  (" + detail + ")"
	}
	state := m.claudeRotationText(claudeAccountLine{state: r.state, until: r.until}, now)
	line := truncateText(mark+name+"  · "+state, width-2)
	switch {
	case selected:
		return m.palette.HeaderMode.Render(line)
	case r.state == "rotation":
		return m.palette.Success.Render(line)
	}
	return m.palette.Dim.Render(line)
}

// accountsStatusLine: the pending sign-in, the removal question or the
// result of the last action ("" when there is nothing to say).
func (m Model) accountsStatusLine(width int) string {
	switch {
	case m.accounts.confirm != nil:
		c := m.accounts.confirm
		text := strings.ReplaceAll(m.tr("tui.accounts.confirmRemove"), "{account}", accountDisplayName(c.provider, c.label, c.email))
		return m.palette.Bold.Render(truncateText(text, width))
	case m.accounts.login != nil:
		l := m.accounts.login
		text := strings.ReplaceAll(m.tr("tui.accounts.pending"), "{account}", accountDisplayName(l.provider, l.label, ""))
		return m.palette.HeaderMode.Render(truncateText(text, width))
	case m.accounts.notice != "":
		if m.accounts.noticeErr {
			return m.palette.Error.Render(truncateText(m.accounts.notice, width))
		}
		return m.palette.Success.Render(truncateText(m.accounts.notice, width))
	}
	return ""
}

// claudeAccountLine is one saved Claude account in the accounts menu with
// its place in the request rotation: every signed-in account is used in turn.
type claudeAccountLine struct {
	label, email string
	// state: "rotation", "limited" (until, when known), "reauth" (needs a
	// new sign-in) or "excluded" (switched off by the user).
	state string
	until time.Time
}

// claudeAccountLines lists the saved Claude accounts (default first) with
// their rotation state, as the GUI Accounts panel shows it. Local files and
// the process-wide cooldowns only; never the network.
func claudeAccountLines(dataDir string, now time.Time) []claudeAccountLine {
	if dataDir == "" {
		return nil
	}
	labels, err := claudeauth.ListAccounts(dataDir)
	if err != nil || len(labels) == 0 {
		return nil
	}
	excluded := rotation.Excluded(dataDir, rotation.Claude)
	out := make([]claudeAccountLine, 0, len(labels))
	for _, label := range labels {
		mgr := claudeauth.NewManagerFor(dataDir, label, claudeauth.Options{})
		line := claudeAccountLine{label: label, email: mgr.Email(), state: "rotation"}
		switch {
		case !mgr.LoggedIn():
			line.state = "reauth"
		case excluded[label]:
			line.state = "excluded"
		default:
			if until, ok := llm.AccountCooldown(llm.ClaudeCooldownKey(label), now); ok {
				line.state, line.until = "limited", until
			} else if until, limited := mgr.UnavailableUntil(now); limited {
				line.state, line.until = "limited", until
			}
		}
		out = append(out, line)
	}
	return out
}

// claudeRotationText is the localized rotation state of one account.
func (m Model) claudeRotationText(l claudeAccountLine, now time.Time) string {
	switch l.state {
	case "limited":
		if l.until.IsZero() {
			return m.tr("acct.state.limited")
		}
		at := l.until.Local()
		layout := "15:04"
		if y, mo, d := at.Date(); y != now.Local().Year() || mo != now.Local().Month() || d != now.Local().Day() {
			layout = "2006-01-02 15:04"
		}
		return strings.ReplaceAll(m.tr("acct.state.limitedUntil"), "{time}", at.Format(layout))
	case "reauth":
		return m.tr("acct.state.reauth")
	case "excluded":
		return m.tr("acct.state.excluded")
	}
	return m.tr("acct.state.rotation")
}

// lowerFirst lowercases the first letter of a catalog label used inside a
// key hint ("Del delete account"), matching the other hints.
func lowerFirst(s string) string {
	for i, r := range s {
		return string(unicode.ToLower(r)) + s[i+utf8.RuneLen(r):]
	}
	return s
}
