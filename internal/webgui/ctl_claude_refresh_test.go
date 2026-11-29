package webgui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A login whose refresh token the server rejected is shown as "session
// expired" (with the last snapshot, stale) in the account view and the
// statistics, never as a working or a silently missing account.
func TestClaudeSessionExpiredIsReportedWithLastUsage(t *testing.T) {
	srv := newTestServer(t, false)
	dir := srv.eng.dataDir
	auth := `{"access_token":"access-secret","refresh_token":"refresh-secret","expires_at":"` + time.Now().Add(-time.Hour).Format(time.RFC3339) + `","login_id":"sha256:abc","reauth_required":true}`
	if err := os.WriteFile(filepath.Join(dir, "claude-auth.json"), []byte(auth), 0600); err != nil {
		t.Fatal(err)
	}
	captured := time.Now().Format(time.RFC3339Nano)
	usage := `{"identity":"abc","usage":{"captured_at":"` + captured + `","source":"account","windows":[{"id":"seven_day","window_seconds":604800,"used_percent":21,"captured_at":"` + captured + `"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "claude-usage.json"), []byte(usage), 0600); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, localProviderRequest(http.MethodGet, "/api/claude/account"))
	body := rec.Body.String()
	if strings.Contains(body, "secret") {
		t.Fatal("account view leaked credentials")
	}
	var view struct {
		LoggedIn       bool   `json:"logged_in"`
		SessionExpired bool   `json:"session_expired"`
		UsageError     string `json:"usage_error"`
		Usage          struct {
			Windows []struct {
				Stale bool `json:"stale"`
			} `json:"windows"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.LoggedIn || !view.SessionExpired || view.UsageError == "" || len(view.Usage.Windows) != 1 || !view.Usage.Windows[0].Stale {
		t.Fatalf("expired view: %s", body)
	}

	accounts := srv.eng.subscriptionUsage()
	if len(accounts) != 1 || !accounts[0].SessionExpired || accounts[0].Error == "" || len(accounts[0].Windows) != 1 || !accounts[0].Windows[0].Stale {
		t.Fatalf("statistics: %+v", accounts)
	}

	// The manual refresh makes no request with a dead login and says why.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, localProviderJSONRequest(http.MethodPost, "/api/claude/refresh", `{}`))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":false`) || !strings.Contains(rec.Body.String(), `"session_expired":true`) {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(srv.eng.subUsage.LastClaudeError("abc"), "expired") {
		t.Fatal("manual refresh outcome not recorded for statistics")
	}

	// The user signs in again (here: written by another SuperCli process, as
	// /login claude in the TUI does). Nothing of the old login may stick: not
	// the expired state, not its "session expired" refresh error.
	fresh := `{"access_token":"new-access","refresh_token":"new-refresh","expires_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `","login_id":"new-login-state"}`
	if err := os.WriteFile(filepath.Join(dir, "claude-auth.json"), []byte(fresh), 0600); err != nil {
		t.Fatal(err)
	}
	accounts = srv.eng.subscriptionUsage()
	if len(accounts) != 1 || accounts[0].SessionExpired || accounts[0].Error != "" {
		t.Fatalf("expired state survived a new login: %+v", accounts)
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, localProviderRequest(http.MethodGet, "/api/claude/account"))
	if body := rec.Body.String(); !strings.Contains(body, `"logged_in":true`) || strings.Contains(body, "session_expired") || strings.Contains(body, "usage_error") {
		t.Fatalf("account view after login: %s", body)
	}
}

func TestClaudeRefreshErrorsAreBoundToTheirLogin(t *testing.T) {
	srv := newTestServer(t, false)
	srv.eng.subUsage.NoteClaudeResult("old", errors.New("Claude session expired"))
	if srv.eng.subUsage.LastClaudeError("old") == "" || srv.eng.subUsage.LastClaudeError("new") != "" {
		t.Fatal("error not bound to its login")
	}
	srv.eng.subUsage.NoteClaudeResult("new", nil)
	if got := srv.eng.subUsage.LastClaudeError("old"); got != "" {
		t.Fatalf("a successful login kept the old error %q", got)
	}
}