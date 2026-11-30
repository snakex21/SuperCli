package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/rotation"
	"supercli/internal/system/browser"
)

// accountsTestMenu opens /accounts on a model whose data dir holds one saved
// Claude account, with the browser redirected to a log file (no real
// browser, no real network).
func accountsTestMenu(t *testing.T) (Model, string) {
	t.Helper()
	openLog := filepath.Join(t.TempDir(), "open.log")
	t.Setenv(browser.DevOpenLogEnv, openLog)
	t.Setenv("DISPLAY", ":0") // codexauth refuses a headless Linux session
	dir := t.TempDir()
	writeClaudeLogin(t, dir, claudeauth.DefaultAccount, "alice@example.test")
	m := New(Options{DataDir: dir, Language: "en", NoColor: true})
	m.enterMenu(interactiveMenu{kind: menuAccounts})
	return m, openLog
}

func pressAccountsKey(t *testing.T, m Model, msg tea.KeyMsg) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

func runeKey(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// waitOpenedURL is the URL SuperCli opened in the "browser".
func waitOpenedURL(t *testing.T, openLog string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(openLog); err == nil {
			if lines := strings.Fields(string(b)); len(lines) > 0 {
				_ = os.Remove(openLog)
				return lines[len(lines)-1]
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no browser sign-in was opened")
	return ""
}

func lineWith(view, needle string) string {
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

// A second Claude account is added from /accounts against a local mock of
// the Claude OAuth endpoints (the menu stays open in a pending state and
// lists the new account when the sign-in ends), switched off and back into
// the rotation, and removed only after confirmation.
func TestAccountsMenuAddsTogglesAndRemovesClaudeAccount(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/authorize":
			back, _ := url.Parse(r.URL.Query().Get("redirect_uri"))
			q := back.Query()
			q.Set("code", "mock-code")
			q.Set("state", r.URL.Query().Get("state"))
			back.RawQuery = q.Encode()
			http.Redirect(w, r, back.String(), http.StatusFound)
		case "/v1/oauth/token":
			fmt.Fprint(w, `{"access_token":"a2","refresh_token":"r2","expires_in":3600,"account":{"uuid":"u2","email_address":"bob@example.test"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()
	t.Setenv(claudeauth.DevAuthBaseEnv, mock.URL)
	m, openLog := accountsTestMenu(t)

	// Rows: + ChatGPT, default (alice), + Claude.
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd := pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.accounts.login == nil || m.accounts.login.label != "account-2" {
		t.Fatalf("Enter on add Claude account did not start a sign-in into a new label: %+v", m.accounts.login)
	}
	if view := m.renderAccountsMenu(); !strings.Contains(view, "Signing in Claude account-2") || !strings.Contains(view, "Esc cancel") {
		t.Fatalf("pending sign-in not shown:\n%s", view)
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	resp, err := http.Get(waitOpenedURL(t, openLog))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("sign-in did not finish")
	}
	next, _ := m.Update(msg)
	m = next.(Model)
	view := m.renderAccountsMenu()
	if m.accounts.login != nil || !strings.Contains(view, "Signed in: Claude account-2") || !strings.Contains(lineWith(view, "bob@example.test"), "In rotation") {
		t.Fatalf("new account not listed after sign-in:\n%s", view)
	}
	if m.mode != modeMenu || m.menu.kind != menuAccounts {
		t.Fatal("the sign-in closed the accounts menu")
	}
	if got := claudeauth.NewManagerFor(m.dataDir, claudeauth.DefaultAccount, claudeauth.Options{}).Email(); got != "alice@example.test" {
		t.Fatalf("the saved account was overwritten: %q", got)
	}

	// Cursor is on account-2 (the add row moved down): switch it off and on.
	if row, _ := m.selectedAccountRow(); row.label != "account-2" {
		t.Fatalf("cursor on %+v", row)
	}
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	if !rotation.Excluded(m.dataDir, rotation.Claude)["account-2"] || !strings.Contains(lineWith(m.renderAccountsMenu(), "bob@example.test"), "Out of rotation") {
		t.Fatalf("Space did not switch the account off:\n%s", m.renderAccountsMenu())
	}
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	if rotation.Excluded(m.dataDir, rotation.Claude)["account-2"] {
		t.Fatal("Space did not put the account back into rotation")
	}

	// Remove: asks first; n keeps it, y removes it.
	m, _ = pressAccountsKey(t, m, runeKey("d"))
	if !strings.Contains(m.renderAccountsMenu(), "Remove Claude account-2 (bob@example.test)?") {
		t.Fatalf("no removal question:\n%s", m.renderAccountsMenu())
	}
	m, _ = pressAccountsKey(t, m, runeKey("n"))
	if !claudeauth.NewManagerFor(m.dataDir, "account-2", claudeauth.Options{}).LoggedIn() || m.menu.kind != menuAccounts {
		t.Fatal("n removed the account or left the menu")
	}
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDelete})
	m, _ = pressAccountsKey(t, m, runeKey("y"))
	view = m.renderAccountsMenu()
	if claudeauth.NewManagerFor(m.dataDir, "account-2", claudeauth.Options{}).LoggedIn() || strings.Contains(view, "bob@example.test (") {
		t.Fatalf("account not removed:\n%s", view)
	}
	if !strings.Contains(view, "Removed Claude account-2") || !strings.Contains(view, "alice@example.test") {
		t.Fatalf("removal result or the other account missing:\n%s", view)
	}
}

// Esc while a sign-in waits in the browser cancels it (the login context
// ends, no account is saved) and keeps the menu open; for both providers.
func TestAccountsMenuCancelStopsPendingLogin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		downs int
		saved func(dir string) bool
	}{
		{"claude", 2, func(dir string) bool {
			return claudeauth.NewManagerFor(dir, "account-2", claudeauth.Options{}).LoggedIn()
		}},
		{"chatgpt", 0, func(dir string) bool {
			_, err := os.Stat(filepath.Join(dir, "auth.json"))
			return err == nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Nothing ever answers: the sign-in waits until cancelled.
			t.Setenv(claudeauth.DevAuthBaseEnv, "http://127.0.0.1:9")
			m, openLog := accountsTestMenu(t)
			for i := 0; i < tc.downs; i++ {
				m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDown})
			}
			m, cmd := pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
			if cmd == nil || m.accounts.login == nil {
				t.Fatal("no sign-in started")
			}
			done := make(chan tea.Msg, 1)
			go func() { done <- cmd() }()
			waitOpenedURL(t, openLog)
			// Other actions wait while the sign-in runs.
			if _, again := pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEnter}); again != nil {
				t.Fatal("a second sign-in started while one is pending")
			}
			m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEsc})
			if m.mode != modeMenu || m.menu.kind != menuAccounts {
				t.Fatal("Esc closed the menu instead of cancelling the sign-in")
			}
			var msg tea.Msg
			select {
			case msg = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("cancel did not stop the pending sign-in")
			}
			next, _ := m.Update(msg)
			m = next.(Model)
			if m.accounts.login != nil || !strings.Contains(m.renderAccountsMenu(), "Sign-in cancelled") {
				t.Fatalf("cancel not reported:\n%s", m.renderAccountsMenu())
			}
			if tc.saved(m.dataDir) {
				t.Fatal("a cancelled sign-in saved an account")
			}
			// The next Esc leaves the menu as usual.
			m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEsc})
			if m.mode == modeMenu && m.menu.kind == menuAccounts {
				t.Fatal("Esc no longer leaves the accounts menu")
			}
		})
	}
}
