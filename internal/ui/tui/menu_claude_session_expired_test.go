package tui

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"supercli/internal/account/claudeauth"
)

// An expired Claude session keeps its usage tab: the last snapshot stays
// visible and the tab says to sign in again, even on a manual refresh (R),
// without a network request.
func TestClaudeUsageTabShowsExpiredSessionWithLastSnapshot(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	tokens, _ := json.Marshal(claudeauth.Tokens{AccessToken: "fixture", RefreshToken: "fixture-r", LoginID: "test-login", ExpiresAt: now.Add(-time.Hour), ReauthRequired: true})
	if err := os.WriteFile(filepath.Join(dir, "claude-auth.json"), tokens, 0600); err != nil {
		t.Fatal(err)
	}
	used := 21.0
	reset := now.Add(24 * time.Hour)
	digest := sha256.Sum256([]byte("test-login"))
	cache, _ := json.Marshal(map[string]any{"identity": fmt.Sprintf("%x", digest[:]), "usage": claudeauth.UsageSnapshot{CapturedAt: now, Windows: []claudeauth.UsageWindow{{ID: "seven_day", WindowSeconds: 604800, UsedPercent: &used, ResetsAt: &reset, CapturedAt: now}}}})
	if err := os.WriteFile(filepath.Join(dir, "claude-usage.json"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	m := New(Options{Home: t.TempDir(), Language: "en", NoColor: true})
	m.dataDir = dir
	m.enterMenu(interactiveMenu{kind: menuUsage, category: 2})
	next, cmd := m.handleUsageKey(tea.KeyMsg{Type: tea.KeyRight})
	if cmd == nil || next.(Model).menu.category != 3 {
		t.Fatal("Claude usage tab hidden for an expired session")
	}
	for _, key := range []tea.KeyMsg{{}, {Type: tea.KeyRunes, Runes: []rune("r")}} {
		if key.Type == tea.KeyRunes {
			next, cmd = m.handleUsageKey(key)
		}
		loaded, _ := next.(Model).Update(cmd())
		m = loaded.(Model)
		if m.menu.usage == nil || !strings.Contains(m.menu.usage.claudeError, "expired") {
			t.Fatalf("expired session not reported: %+v", m.menu.usage)
		}
		if rows := m.claudeUsageItems(); len(rows) != 1 || !strings.Contains(rows[0].badge, "79%") {
			t.Fatalf("last snapshot not kept: %+v", rows)
		}
	}
}
