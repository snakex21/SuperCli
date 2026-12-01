package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"supercli/internal/account/rotation"
)

// accountsMoveTo presses Down until the cursor is on the add row of provider
// (or on the account label when label is set), independent of row order.
func accountsMoveTo(t *testing.T, m Model, provider, label string) Model {
	t.Helper()
	for i, r := range m.accountRows() {
		if r.provider == provider && ((label == "" && r.isAdd) || (label != "" && r.label == label)) {
			for m.menu.cursor < i {
				m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDown})
			}
			return m
		}
	}
	t.Fatalf("no accounts row %s/%q", provider, label)
	return m
}

// audit-146 D10: the GUI's Konta shows Claude first and ChatGPT second; the
// TUI /accounts listed ChatGPT first under a "ChatGPT accounts" title. Both
// now use one order, under one "Accounts" title with a heading per provider.
func TestAudit146AccountsMenuOrderMatchesGUI(t *testing.T) {
	m := New(Options{DataDir: t.TempDir(), Language: "pl"})
	m.enterMenu(interactiveMenu{kind: menuAccounts})
	rows := m.accountRows()
	if len(rows) != 2 || rows[0].provider != rotation.Claude || rows[1].provider != rotation.Codex {
		t.Fatalf("rows: %+v, want Claude then ChatGPT", rows)
	}
	view := ansi.Strip(m.renderAccountsMenu())
	title := strings.Index(view, m.tr("tui.menu_navigation.8a7c8b67fe"))
	claude := strings.Index(view, m.tr("acct.claudeTitle"))
	chatgpt := strings.Index(view, m.tr("tui.menu_accounts.4c505d7ed8"))
	if title < 0 || claude < 0 || chatgpt < 0 || !(title < claude && claude < chatgpt) {
		t.Fatalf("want title, Claude heading, ChatGPT heading in this order:\n%s", view)
	}
}
