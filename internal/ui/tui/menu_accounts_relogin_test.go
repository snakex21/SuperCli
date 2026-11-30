package tui

import (
	"encoding/base64"
	"encoding/json"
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
	"supercli/internal/account/codexauth"
	"supercli/internal/llm/providers"
)

// finishMenuLogin follows the sign-in page the menu opened (local mock only)
// and feeds the finished sign-in back into the model.
func finishMenuLogin(t *testing.T, m Model, cmd tea.Cmd, openLog string) Model {
	t.Helper()
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	page := waitOpenedURL(t, openLog)
	if u, err := url.Parse(page); err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
		t.Fatalf("the sign-in page is not the local mock: %s", page)
	}
	resp, err := http.Get(page)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	select {
	case msg := <-done:
		next, _ := m.Update(msg)
		return next.(Model)
	case <-time.After(15 * time.Second):
		t.Fatal("sign-in did not finish")
	}
	return m
}

// An expired Claude account is signed in again from /accounts into the SAME
// label (Enter on its row): it is back in rotation and no new account is
// added.
func TestAccountsMenuSignsInExpiredClaudeAgain(t *testing.T) {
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
			fmt.Fprint(w, `{"access_token":"fresh","refresh_token":"fresh-r","expires_in":3600,"account":{"uuid":"u1","email_address":"alice@example.test"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()
	t.Setenv(claudeauth.DevAuthBaseEnv, mock.URL)
	m, openLog := accountsTestMenu(t)
	// The saved account's session can no longer be renewed.
	path := filepath.Join(m.dataDir, "claude-auth.json")
	expired := `{"access_token":"old","refresh_token":"old-r","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","email":"alice@example.test","reauth_required":true}`
	if err := os.WriteFile(path, []byte(expired), 0o600); err != nil {
		t.Fatal(err)
	}
	if claudeauth.NewManagerFor(m.dataDir, claudeauth.DefaultAccount, claudeauth.Options{}).LoggedIn() {
		t.Fatal("fixture: the account is not expired")
	}
	// Rows: + ChatGPT, default (alice): Enter on the expired account.
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd := pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.accounts.login == nil || m.accounts.login.label != claudeauth.DefaultAccount {
		t.Fatalf("Enter on the expired account did not sign it in again: %+v", m.accounts.login)
	}
	m = finishMenuLogin(t, m, cmd, openLog)
	if !claudeauth.NewManagerFor(m.dataDir, claudeauth.DefaultAccount, claudeauth.Options{}).LoggedIn() {
		t.Fatal("the account was not signed in again")
	}
	labels, _ := claudeauth.ListAccounts(m.dataDir)
	if len(labels) != 1 {
		t.Fatalf("a new account was added instead of signing in again: %v", labels)
	}
	if line := lineWith(m.renderAccountsMenu(), "alice@example.test"); !strings.Contains(line, "In rotation") {
		t.Fatalf("the account is not back in rotation:\n%s", m.renderAccountsMenu())
	}
}

func fakeCodexJWT(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

// A ChatGPT account is added from /accounts against a local mock of the
// ChatGPT OAuth endpoints, next to the saved one, without overwriting it.
func TestAccountsMenuAddsChatGPTAccount(t *testing.T) {
	if codexauth.IsHeadless() {
		t.Skip("no desktop session for the OAuth flow")
	}
	issued := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/authorize":
			back, _ := url.Parse(r.URL.Query().Get("redirect_uri"))
			q := back.Query()
			q.Set("code", "mock-code")
			q.Set("state", r.URL.Query().Get("state"))
			back.RawQuery = q.Encode()
			http.Redirect(w, r, back.String(), http.StatusFound)
		case "/oauth/token":
			issued++
			auth := map[string]any{"chatgpt_account_id": "frank-acct", "chatgpt_plan_type": "plus"}
			fmt.Fprintf(w, `{"id_token":%q,"access_token":%q,"refresh_token":"frank-r"}`,
				fakeCodexJWT(map[string]any{"email": "frank@example.test", "https://api.openai.com/auth": auth}),
				fakeCodexJWT(map[string]any{"https://api.openai.com/auth": auth}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()
	m, openLog := accountsTestMenu(t)
	// One ChatGPT account is already saved.
	saved := `{"tokens":{"id_token":"` + fakeCodexJWT(map[string]any{"email": "erin@example.test"}) + `","access_token":"x","refresh_token":"y"}}`
	if err := os.WriteFile(filepath.Join(m.dataDir, "auth.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	pm := providers.NewManager(m.dataDir)
	pm.SetCodexAuthOptions(codexauth.Options{Issuer: mock.URL, BackendURL: mock.URL + "/backend", ClientID: "fixture-client"})
	m.providerMgr = pm
	// Rows: the saved ChatGPT account, then "+ ChatGPT account".
	m, _ = pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd := pressAccountsKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.accounts.login == nil || m.accounts.login.label != "account-2" {
		t.Fatalf("Enter on add ChatGPT account did not start a sign-in into a new label: %+v", m.accounts.login)
	}
	m = finishMenuLogin(t, m, cmd, openLog)
	if issued != 1 {
		t.Fatalf("token requests: %d", issued)
	}
	first, _ := codexauth.NewManagerFor(m.dataDir, codexauth.DefaultAccount, codexauth.Options{}).Account()
	second, _ := codexauth.NewManagerFor(m.dataDir, "account-2", codexauth.Options{}).Account()
	if first.Email != "erin@example.test" || second.Email != "frank@example.test" {
		t.Fatalf("the new sign-in overwrote the saved account: %+v / %+v", first, second)
	}
	if !strings.Contains(m.renderAccountsMenu(), "frank@example.test") {
		t.Fatalf("the new account is not listed:\n%s", m.renderAccountsMenu())
	}
}
