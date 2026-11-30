package tui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
	"supercli/internal/account/rotation"
	"supercli/internal/llm"
	"supercli/internal/system/browser"
)

// accountsMenuState is the /accounts menu state that outlives one frame: a
// browser sign-in in progress, a removal waiting for confirmation and the
// result of the last action. The list itself is re-read from disk on every
// frame, so it is always current.
type accountsMenuState struct {
	login     *accountLogin
	confirm   *accountRow
	notice    string
	noticeErr bool
	seq       int
}

// accountLogin is a pending browser sign-in started from the menu; cancel
// ends its context (the OAuth loopback stops waiting).
type accountLogin struct {
	id              int
	provider, label string
	cancel          context.CancelFunc
}

// accountLoginDoneMsg ends a pending sign-in (id guards against a stale one).
type accountLoginDoneMsg struct {
	id              int
	provider, label string
	err             error
	cancelled       bool
}

// beginAccountLogin starts the OAuth browser sign-in of provider into label
// ("" = a NEW label, so a saved account is never overwritten) the same way
// /login does: Claude through browser.Open (the localized callback page),
// ChatGPT through codexauth (which opens the browser itself) with the
// configured [codex_auth] options. The menu stays open in a pending state.
func (m Model) beginAccountLogin(provider, label string) (tea.Model, tea.Cmd) {
	if m.accounts.login != nil || m.dataDir == "" {
		return m, nil
	}
	if label == "" {
		if provider == rotation.Claude {
			label = claudeauth.NewAccountLabel(m.dataDir)
		} else {
			label = codexauth.NewAccountLabel(m.dataDir)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.accounts.seq++
	id := m.accounts.seq
	m.accounts.login = &accountLogin{id: id, provider: provider, label: label, cancel: cancel}
	m.accounts.confirm, m.accounts.notice, m.accounts.noticeErr = nil, "", false
	dataDir, language, mgr, caps := m.dataDir, m.language, m.providerMgr, m.caps
	return m, func() tea.Msg {
		defer cancel()
		var err error
		var provName string
		if provider == rotation.Claude {
			err = claudeauth.NewManagerFor(dataDir, label, claudeauth.Options{Language: language}).Login(ctx, browser.Open)
			if err == nil && mgr != nil {
				provName, err = mgr.EnsureClaudeProvider()
			}
		} else {
			opts := codexauth.Options{}
			if mgr != nil {
				opts = mgr.CodexAuthOptions()
			}
			opts.Language = language
			var status strings.Builder
			_, err = codexauth.NewManagerFor(dataDir, label, opts).Login(ctx, &status)
			if err == nil && mgr != nil {
				provName, err = mgr.EnsureCodexProvider()
			}
		}
		if err == nil && provName != "" && caps != nil {
			// Model discovery for the provider, as /login does; a failure
			// does not undo the saved sign-in.
			if scan := mgr.ScanProvider(provName, caps); scan.Err != nil {
				log.Printf("accounts: discover %s models: %v", provName, scan.Err)
			}
		}
		return accountLoginDoneMsg{id: id, provider: provider, label: label, err: err, cancelled: ctx.Err() != nil}
	}
}

// accountLoginDone ends the pending state and reports the result; the list
// re-reads the saved accounts on the next frame.
func (m Model) accountLoginDone(msg accountLoginDoneMsg) Model {
	if m.accounts.login == nil || m.accounts.login.id != msg.id {
		return m
	}
	m.accounts.login = nil
	name := accountDisplayName(msg.provider, msg.label, "")
	switch {
	case msg.cancelled && (msg.err == nil || errors.Is(msg.err, context.Canceled) || strings.Contains(msg.err.Error(), "cancel")):
		m.accounts.notice, m.accounts.noticeErr = m.tr("tui.accounts.cancelled"), true
	case msg.err != nil:
		m.accounts.notice, m.accounts.noticeErr = strings.ReplaceAll(m.tr("tui.accounts.failed"), "{error}", msg.err.Error()), true
	default:
		m.accounts.notice, m.accounts.noticeErr = strings.ReplaceAll(m.tr("tui.accounts.signedIn"), "{account}", name), false
		m.codexAccountsChanged = true
	}
	if m.mode == modeMenu && m.menu.kind == menuAccounts {
		m.clampMenuCursor()
	}
	return m
}

// removeConfirmedAccount signs the confirmed account out (its saved
// credentials are deleted) and drops its rotation switch-off; the menu
// stays open and re-renders without it.
func (m Model) removeConfirmedAccount() (tea.Model, tea.Cmd, bool) {
	c := m.accounts.confirm
	m.accounts.confirm = nil
	if c == nil {
		return m, nil, true
	}
	var err error
	if c.provider == rotation.Claude {
		err = claudeauth.NewManagerFor(m.dataDir, c.label, claudeauth.Options{}).Logout()
	} else {
		mgr := codexauth.NewManagerFor(m.dataDir, c.label, codexauth.Options{})
		info, _ := mgr.Account()
		if err = mgr.Logout(); err == nil && info.AccountID != "" {
			// Drop its saved usage snapshot too, as /logout does.
			if clearErr := llm.ClearCodexAccountRateLimits(m.dataDir, info.AccountID); clearErr != nil {
				log.Printf("accounts: clear usage snapshot: %v", clearErr)
			}
		}
	}
	if err == nil {
		err = rotation.SetExcluded(m.dataDir, c.provider, c.label, false)
	}
	if err != nil {
		m.accounts.notice, m.accounts.noticeErr = fmt.Sprint(err), true
		return m, nil, true
	}
	m.accounts.notice = strings.ReplaceAll(m.tr("tui.accounts.removed"), "{account}", accountDisplayName(c.provider, c.label, c.email))
	m.accounts.noticeErr = false
	m.codexAccountsChanged = true
	m.clampMenuCursor()
	return m, nil, true
}
