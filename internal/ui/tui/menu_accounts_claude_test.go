package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/rotation"
	"supercli/internal/llm"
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

// Several Claude accounts are listed in the accounts menu with their place
// in the request rotation (no single active account); the ChatGPT rows
// (cursor, Enter, d) are unchanged.
func TestAccountsMenuListsClaudeAccountsWithRotationState(t *testing.T) {
	m := New(Options{DataDir: t.TempDir(), Language: "en"})
	writeClaudeLogin(t, m.dataDir, claudeauth.DefaultAccount, "alice@example.test")
	writeClaudeLogin(t, m.dataDir, "account-2", "bob@example.test")
	writeClaudeLogin(t, m.dataDir, "account-3", "carol@example.test")
	writeClaudeLogin(t, m.dataDir, "account-4", "dave@example.test")
	reauth := `{"access_token":"synthetic","refresh_token":"synthetic-refresh","reauth_required":true,"email":"dave@example.test"}`
	if err := os.WriteFile(filepath.Join(m.dataDir, "claude-auth-account-4.json"), []byte(reauth), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rotation.SetExcluded(m.dataDir, rotation.Claude, "account-2", true); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(90 * time.Minute)
	llm.NoteAccountCooldown(llm.ClaudeCooldownKey("account-3"), until)
	t.Cleanup(func() { llm.NoteAccountCooldown(llm.ClaudeCooldownKey("account-3"), time.Now()) })
	m.enterMenu(interactiveMenu{kind: menuAccounts})
	view := m.renderAccountsMenu()
	if !strings.Contains(view, "Claude accounts") {
		t.Fatalf("Claude accounts missing from the accounts menu:\n%s", view)
	}
	want := map[string]string{
		"alice@example.test": "· In rotation",
		"bob@example.test":   "· Out of rotation",
		"carol@example.test": "· Limited until " + until.Local().Format("15:04"),
		"dave@example.test":  "· Needs a new sign-in",
	}
	if until.Local().YearDay() != time.Now().YearDay() {
		want["carol@example.test"] = "· Limited until " + until.Local().Format("2006-01-02 15:04")
	}
	for email, state := range want {
		found := false
		for _, line := range strings.Split(view, "\n") {
			if strings.Contains(line, email) {
				found = true
				if !strings.Contains(line, state) {
					t.Fatalf("%s: want %q in %q\n%s", email, state, line, view)
				}
			}
		}
		if !found {
			t.Fatalf("%s not listed:\n%s", email, view)
		}
	}
	if strings.Contains(view, "· active") || !strings.Contains(view, "used in turn") {
		t.Fatalf("an active account or no rotation hint:\n%s", view)
	}
	rows := m.accountRows()
	// Claude first, like the GUI's Konta tabs (audit-146 D10).
	if len(rows) != 6 || !rows[4].isAdd || rows[4].provider != rotation.Claude || !rows[5].isAdd || rows[5].provider != rotation.Codex {
		t.Fatalf("want four Claude accounts, the Claude add row and the ChatGPT add row: %+v", rows)
	}
}

func TestAccountsMenuWithoutClaudeAccountsOffersAddingOne(t *testing.T) {
	m := New(Options{DataDir: t.TempDir(), Language: "en"})
	m.enterMenu(interactiveMenu{kind: menuAccounts})
	view := m.renderAccountsMenu()
	if !strings.Contains(view, "add Claude account") || !strings.Contains(view, "add ChatGPT account") || strings.Contains(view, "[on]") {
		t.Fatalf("add actions missing or phantom accounts:\n%s", view)
	}
}
