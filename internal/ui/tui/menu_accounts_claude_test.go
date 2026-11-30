package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supercli/internal/account/claudeauth"
)

// writeClaudeLogin saves a synthetic Claude login (no network) the way a
// browser sign-in does: claude-auth.json for the default account,
// claude-auth-<label>.json for the others.
func writeClaudeLogin(t *testing.T, dir, label, email string) {
	t.Helper()
	name := "claude-auth.json"
	if label != claudeauth.DefaultAccount {
		name = "claude-auth-" + label + ".json"
	}
	body := `{"access_token":"synthetic","refresh_token":"synthetic-refresh","expires_at":"` +
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","email":"` + email + `"}`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Several Claude accounts are listed in the accounts menu with the active
// one marked; the ChatGPT rows (cursor, Enter, d) are unchanged.
func TestAccountsMenuListsClaudeAccountsWithActiveMarker(t *testing.T) {
	m := New(Options{DataDir: t.TempDir(), Language: "en"})
	writeClaudeLogin(t, m.dataDir, claudeauth.DefaultAccount, "alice@example.test")
	writeClaudeLogin(t, m.dataDir, "account-2", "bob@example.test")
	if err := claudeauth.SetActiveAccount(m.dataDir, "account-2"); err != nil {
		t.Fatal(err)
	}
	m.enterMenu(interactiveMenu{kind: menuAccounts})
	view := m.renderAccountsMenu()
	if !strings.Contains(view, "Claude accounts") || !strings.Contains(view, "alice@example.test") || !strings.Contains(view, "bob@example.test") {
		t.Fatalf("Claude accounts missing from the accounts menu:\n%s", view)
	}
	var activeLine string
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "· active") {
			if activeLine != "" {
				t.Fatalf("more than one active Claude account:\n%s", view)
			}
			activeLine = line
		}
	}
	if !strings.Contains(activeLine, "bob@example.test") {
		t.Fatalf("the active marker is not on the active account: %q\n%s", activeLine, view)
	}
	if rows := m.accountRows(); len(rows) != 1 || !rows[0].isAdd {
		t.Fatalf("Claude accounts must not become ChatGPT menu rows: %+v", rows)
	}
}

func TestAccountsMenuWithoutClaudeAccountsHasNoClaudeSection(t *testing.T) {
	m := New(Options{DataDir: t.TempDir(), Language: "en"})
	m.enterMenu(interactiveMenu{kind: menuAccounts})
	if view := m.renderAccountsMenu(); strings.Contains(view, "Claude accounts") {
		t.Fatalf("empty Claude section shown:\n%s", view)
	}
}
