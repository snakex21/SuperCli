package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"supercli/internal/account/claudeauth"
	"supercli/internal/system/browser"
)

// End to end against a local mock of the Claude OAuth/usage endpoints (no
// real network): the TUI usage tab of an expired session says so, a new
// sign-in through the same path /login claude uses (browser.Open) clears it,
// and R re-fetches the usage in place. SUPERCLI_TUI_E2E_DUMP=<dir> writes
// each rendered frame there.
func TestClaudeTUIExpiredLoginRefreshEndToEnd(t *testing.T) {
	var mu sync.Mutex
	access, refresh, used, issued := map[string]bool{}, map[string]bool{}, 10.0, 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/oauth/authorize":
			back, _ := url.Parse(r.URL.Query().Get("redirect_uri"))
			q := back.Query()
			q.Set("code", "mock-code")
			q.Set("state", r.URL.Query().Get("state"))
			back.RawQuery = q.Encode()
			http.Redirect(w, r, back.String(), http.StatusFound)
		case "/v1/oauth/token":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["grant_type"] == "refresh_token" && !refresh[fmt.Sprint(body["refresh_token"])] {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			issued++
			at, rt := fmt.Sprintf("a%d", issued), fmt.Sprintf("r%d", issued)
			access[at], refresh[rt] = true, true
			fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"expires_in":3600}`, at, rt)
		case "/api/oauth/usage":
			if !access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			used += 7
			fmt.Fprintf(w, `{"five_hour":{"utilization":%g,"resets_at":%q}}`, used, time.Now().Add(3*time.Hour).UTC().Format(time.RFC3339))
		default:
			t.Errorf("unexpected mock request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()
	openLog := filepath.Join(t.TempDir(), "open.log")
	t.Setenv(claudeauth.DevAuthBaseEnv, mock.URL)
	t.Setenv(browser.DevOpenLogEnv, openLog)
	dump := os.Getenv("SUPERCLI_TUI_E2E_DUMP")
	frame := 0
	save := func(name, view string) {
		frame++
		if dump != "" {
			_ = os.MkdirAll(dump, 0700)
			_ = os.WriteFile(filepath.Join(dump, fmt.Sprintf("%02d-%s.txt", frame, name)), []byte(view), 0600)
		}
	}

	dir := t.TempDir()
	// 1. Signed in, then the server revokes everything: R detects it.
	mgr := claudeauth.NewManager(dir, claudeauth.Options{})
	login := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- mgr.Login(ctx, browser.Open) }()
		// The "browser": follow the URL SuperCli opened (authorize ->
		// redirect -> loopback callback).
		var raw string
		for raw == "" && ctx.Err() == nil {
			b, _ := os.ReadFile(openLog)
			lines := strings.Fields(string(b))
			if len(lines) > 0 {
				raw = lines[len(lines)-1]
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = os.Remove(openLog)
		resp, err := http.Get(raw)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	login()
	if _, err := mgr.RefreshUsage(context.Background()); err != nil {
		t.Fatal(err)
	}
	m := New(Options{Home: t.TempDir(), Language: "en", NoColor: true})
	m.dataDir = dir
	m.enterMenu(interactiveMenu{kind: menuUsage, category: 2})
	next, cmd := m.handleUsageKey(tea.KeyMsg{Type: tea.KeyRight})
	loaded, _ := next.(Model).Update(cmd())
	m = loaded.(Model)
	save("signed-in", m.renderClaudeUsageMenu())
	if !strings.Contains(m.renderClaudeUsageMenu(), "83%") {
		t.Fatalf("signed-in usage missing:\n%s", m.renderClaudeUsageMenu())
	}

	mu.Lock()
	access, refresh = map[string]bool{}, map[string]bool{}
	mu.Unlock()
	next, cmd = m.handleUsageKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	loading := next.(Model).renderClaudeUsageMenu()
	save("refreshing", loading)
	if !strings.Contains(loading, "83%") {
		t.Fatal("refresh cleared the shown values while loading (flicker)")
	}
	loaded, _ = next.(Model).Update(cmd())
	m = loaded.(Model)
	view := m.renderClaudeUsageMenu()
	save("session-expired", view)
	if !strings.Contains(view, "session expired") || !mgr.SessionExpired() {
		t.Fatalf("expired session not shown:\n%s", view)
	}
	if !claudeUsageTabVisible(dir) {
		t.Fatal("Claude tab hidden for an expired session")
	}

	// 2. Sign in again (the /login claude path), then R: cleared, re-fetched.
	login()
	next, cmd = m.handleUsageKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	loaded, _ = next.(Model).Update(cmd())
	m = loaded.(Model)
	view = m.renderClaudeUsageMenu()
	save("signed-in-again", view)
	if strings.Contains(view, "expired") || m.menu.usage.claudeError != "" || !strings.Contains(view, "76%") {
		t.Fatalf("re-login did not clear the expired state or re-fetch usage:\n%s", view)
	}
	if label := m.subscriptionRemainingLabel(); !strings.Contains(label, "Claude 76%") {
		t.Fatalf("status label: %q", label)
	}
}
