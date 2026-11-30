package claudeauth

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
)

// mockClaudeOAuth is a token endpoint that issues one account per
// authorization code ("code-<name>"): tokens "<name>-access", account
// "<name>-uuid", email "<name>@example.test". No real Anthropic call.
func mockClaudeOAuth(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	refreshed := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body["grant_type"] {
		case "authorization_code":
			name := strings.TrimPrefix(fmt.Sprint(body["code"]), "code-")
			fmt.Fprintf(w, `{"access_token":"%s-access","refresh_token":"%s-refresh","expires_in":3600,"account":{"uuid":"%s-uuid","email_address":"%s@example.test"}}`, name, name, name, name)
		default:
			name := strings.TrimSuffix(fmt.Sprint(body["refresh_token"]), "-refresh")
			mu.Lock()
			refreshed[name]++
			n := refreshed[name]
			mu.Unlock()
			fmt.Fprintf(w, `{"access_token":"%s-access-%d","expires_in":3600}`, name, n)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// loginAs completes a browser sign-in for account name through the mock.
func loginAs(t *testing.T, m *Manager, name string) {
	t.Helper()
	err := m.Login(context.Background(), func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		q := u.Query()
		resp, err := http.Get(q.Get("redirect_uri") + "?code=code-" + name + "&state=" + url.QueryEscape(q.Get("state")))
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	})
	if err != nil {
		t.Fatalf("login %s: %v", name, err)
	}
}

func TestTwoClaudeAccountsSwitchAndRemove(t *testing.T) {
	server := mockClaudeOAuth(t)
	dir := t.TempDir()
	opts := Options{ClientID: "test-client", TokenURL: server.URL}
	if got := NewAccountLabel(dir); got != DefaultAccount {
		t.Fatalf("first account label %q", got)
	}
	loginAs(t, NewManagerFor(dir, NewAccountLabel(dir), opts), "alice")
	second := NewAccountLabel(dir)
	if second != "account-2" {
		t.Fatalf("second account label %q", second)
	}
	loginAs(t, NewManagerFor(dir, second, opts), "bob")
	if third := NewAccountLabel(dir); third != "account-3" {
		t.Fatalf("third account label %q", third)
	}
	labels, err := ListAccounts(dir)
	if err != nil || strings.Join(labels, ",") != "default,account-2" {
		t.Fatalf("accounts %v %v", labels, err)
	}
	// Adding an account never changes the one in use.
	if ActiveAccount(dir) != DefaultAccount {
		t.Fatalf("active after adding: %q", ActiveAccount(dir))
	}
	if NewManagerFor(dir, second, opts).Email() != "bob@example.test" || NewManager(dir, opts).Email() != "alice@example.test" {
		t.Fatal("accounts overwrote each other")
	}
	source := ActiveTokens{DataDir: dir, Options: opts}
	if token, err := source.AccessToken(context.Background(), false); err != nil || token != "alice-access" {
		t.Fatalf("active token %q %v", token, err)
	}
	if err := SetActiveAccount(dir, second); err != nil {
		t.Fatal(err)
	}
	if token, err := source.AccessToken(context.Background(), false); err != nil || token != "bob-access" {
		t.Fatalf("switched token %q %v", token, err)
	}
	if err := SetActiveAccount(dir, "nobody"); err == nil {
		t.Fatal("activated an account that does not exist")
	}
	// A 401 for alice's token renews alice, even though bob is active.
	if token, err := source.RefreshRejected(context.Background(), "alice-access"); err != nil || token != "alice-access-1" {
		t.Fatalf("renewal of the owning account: %q %v", token, err)
	}
	if NewManagerFor(dir, second, opts).Identity() == "" {
		t.Fatal("bob lost")
	}
	// Removing the active account: the remaining one takes over.
	if err := NewManagerFor(dir, second, opts).Logout(); err != nil {
		t.Fatal(err)
	}
	if ActiveAccount(dir) != DefaultAccount {
		t.Fatalf("active after removing it: %q", ActiveAccount(dir))
	}
	if token, err := source.AccessToken(context.Background(), false); err != nil || !strings.HasPrefix(token, "alice-access") {
		t.Fatalf("token after removal %q %v", token, err)
	}
}

// An installation from before multi-account support: one classic
// claude-auth.json (no email, no claude-active.json) and its usage file.
// It must stay logged in and active, with its usage, without a new sign-in.
func TestSingleClaudeLoginMigratesWithoutSigningInAgain(t *testing.T) {
	dir := t.TempDir()
	old := Tokens{AccessToken: "old-access", RefreshToken: "old-refresh", AccountID: "old-uuid", ExpiresAt: time.Now().Add(time.Hour)}
	b, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(dir, "claude-auth.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	used := 42.0
	usage, _ := json.Marshal(usageFile{Identity: tokenIdentity(old), Usage: UsageSnapshot{CapturedAt: time.Now(), Source: "account", Windows: []UsageWindow{{ID: "five_hour", WindowSeconds: 18000, UsedPercent: &used, CapturedAt: time.Now()}}}})
	if err := os.WriteFile(filepath.Join(dir, "claude-usage.json"), usage, 0o600); err != nil {
		t.Fatal(err)
	}
	labels, _ := ListAccounts(dir)
	if len(labels) != 1 || labels[0] != DefaultAccount || ActiveAccount(dir) != DefaultAccount {
		t.Fatalf("migrated accounts %v active %q", labels, ActiveAccount(dir))
	}
	mgr := NewManager(dir, Options{})
	if !mgr.LoggedIn() || mgr.Label() != DefaultAccount {
		t.Fatal("the existing login is not used")
	}
	if token, err := (ActiveTokens{DataDir: dir}).AccessToken(context.Background(), false); err != nil || token != "old-access" {
		t.Fatalf("token %q %v", token, err)
	}
	if u := mgr.Usage(); u == nil || len(u.Windows) != 1 || *u.Windows[0].UsedPercent != 42 {
		t.Fatalf("usage of the existing login lost: %+v", u)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("migration wrote files: %v", entries)
	}
}

// The same Claude account signed in twice moves its fresh login onto the
// existing label; per-account usage files never mix.
func TestClaudeMoveToAndUsagePerAccount(t *testing.T) {
	server := mockClaudeOAuth(t)
	dir := t.TempDir()
	opts := Options{ClientID: "test-client", TokenURL: server.URL}
	loginAs(t, NewManagerFor(dir, DefaultAccount, opts), "carol")
	loginAs(t, NewManagerFor(dir, "account-2", opts), "dave")
	for label, value := range map[string]float64{DefaultAccount: 10, "account-2": 90} {
		m := NewManagerFor(dir, label, opts)
		v := value
		if err := m.saveUsage(m.Identity(), UsageSnapshot{CapturedAt: time.Now(), Windows: []UsageWindow{{ID: "five_hour", UsedPercent: &v, CapturedAt: time.Now()}}}); err != nil {
			t.Fatal(err)
		}
	}
	if u := NewManagerFor(dir, "account-2", opts).Usage(); u == nil || *u.Windows[0].UsedPercent != 90 {
		t.Fatalf("account-2 usage %+v", u)
	}
	if u := NewManagerFor(dir, DefaultAccount, opts).Usage(); u == nil || *u.Windows[0].UsedPercent != 10 {
		t.Fatalf("default usage %+v", u)
	}
	loginAs(t, NewManagerFor(dir, "account-3", opts), "carol")
	if err := NewManagerFor(dir, "account-3", opts).MoveTo(NewManagerFor(dir, DefaultAccount, opts)); err != nil {
		t.Fatal(err)
	}
	labels, _ := ListAccounts(dir)
	if strings.Join(labels, ",") != "default,account-2" {
		t.Fatalf("duplicate kept: %v", labels)
	}
}
