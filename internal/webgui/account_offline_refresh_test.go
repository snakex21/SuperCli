package webgui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/account/authnet/authnettest"
	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
)

// The user's report: with no internet SuperCli says it cannot refresh the
// token; a minute later, with the connection back, the refresh button still
// did not help. Now the button makes a real new attempt every time: offline
// it says "no network" and keeps the login; online it renews the token, and
// the error shown with the account is gone.
func TestClaudeRefreshButtonOfflineThenOnline(t *testing.T) {
	var refreshes atomic.Int32
	mock := http.NewServeMux()
	mock.HandleFunc("/v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		n := refreshes.Add(1)
		fmt.Fprintf(w, `{"access_token":"access-%d","refresh_token":"refresh-%d","expires_in":3600}`, n, n)
	})
	mock.HandleFunc("/api/oauth/usage", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"five_hour":{"utilization":12,"resets_at":"`+time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339)+`"}}`)
	})
	host := authnettest.Offline(t, mock)
	t.Setenv(claudeauth.DevAuthBaseEnv, host.URL)
	srv := newTestServer(t, false)
	auth := `{"access_token":"access-0","refresh_token":"refresh-0","expires_at":"` + time.Now().Add(-time.Minute).Format(time.RFC3339) + `","login_id":"sha256:abc"}`
	if err := os.WriteFile(filepath.Join(srv.eng.dataDir, "claude-auth.json"), []byte(auth), 0600); err != nil {
		t.Fatal(err)
	}
	press := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, localProviderJSONRequest(http.MethodPost, "/api/claude/refresh", `{}`))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
		}
		return out
	}
	identity := claudeauth.NewManager(srv.eng.dataDir, claudeauth.Options{}).Identity()

	out := press()
	if out["ok"] != false || out["logged_in"] != true || out["session_expired"] == true ||
		!strings.HasPrefix(fmt.Sprint(out["usage_error"]), "Claude: no network connection; ") {
		t.Fatalf("offline refresh: %v", out)
	}
	if !strings.Contains(srv.eng.subUsage.LastClaudeError(identity), "no network connection") {
		t.Fatal("the offline outcome is not shown with the account")
	}

	host.Online()
	out = press()
	if out["ok"] != true || out["usage_error"] != nil || refreshes.Load() != 1 {
		t.Fatalf("refresh after the connection came back: %v (token requests %d)", out, refreshes.Load())
	}
	identity = claudeauth.NewManager(srv.eng.dataDir, claudeauth.Options{}).Identity()
	if e := srv.eng.subUsage.LastClaudeError(identity); e != "" {
		t.Fatalf("the offline error stayed after a successful refresh: %q", e)
	}
	// Every press is a real request, never a replay of an earlier outcome.
	press()
	if refreshes.Load() != 2 {
		t.Fatalf("a second press made no new token request: %d", refreshes.Load())
	}
}

// ChatGPT (Codex): the same for the account's refresh button. Offline the
// account stays signed in and in the rotation, with a "no network" error;
// online the refresh succeeds and the stale error is cleared.
func TestCodexRefreshButtonOfflineThenOnline(t *testing.T) {
	var refreshes atomic.Int32
	mock := http.NewServeMux()
	mock.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		n := refreshes.Add(1)
		fmt.Fprintf(w, `{"access_token":"access-%d","refresh_token":"refresh-%d"}`, n, n)
	})
	host := authnettest.Offline(t, mock)
	srv := newTestServer(t, false)
	cfg := fmt.Sprintf("[codex_auth]\nissuer = %q\nbackend_url = %q\nclient_id = \"fixture-client\"\n", host.URL, host.URL+"/backend")
	if err := os.WriteFile(filepath.Join(srv.eng.dataDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := codexauth.NewManagerFor(srv.eng.dataDir, codexauth.DefaultAccount, codexauth.Options{})
	if err := codexauth.Save(mgr.Path(), &codexauth.AuthFile{Tokens: &codexauth.TokenData{AccessToken: "access-0", RefreshToken: "refresh-0"}, LastRefresh: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	press := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, localProviderJSONRequest(http.MethodPost, "/api/codex/refresh", `{"label":"default"}`))
		return rec
	}

	rec := press()
	if rec.Code != http.StatusBadRequest || !strings.HasPrefix(rec.Body.String(), "ChatGPT: no network connection; ") {
		t.Fatalf("offline refresh: %d %s", rec.Code, rec.Body.String())
	}
	if !mgr.LoggedIn() || !strings.Contains(srv.eng.subUsage.LastError(codexauth.DefaultAccount), "no network connection") {
		t.Fatalf("offline: logged in %v, shown error %q", mgr.LoggedIn(), srv.eng.subUsage.LastError(codexauth.DefaultAccount))
	}
	state, _ := codexRotationState(srv.eng.dataDir, codexauth.DefaultAccount, mgr.LoggedIn(), nil)
	if state != "rotation" {
		t.Fatalf("an offline refresh took the account out of the rotation: %q", state)
	}

	host.Online()
	rec = press()
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) || refreshes.Load() != 1 {
		t.Fatalf("refresh after the connection came back: %d %s", rec.Code, rec.Body.String())
	}
	if e := srv.eng.subUsage.LastError(codexauth.DefaultAccount); strings.Contains(e, "no network connection") {
		t.Fatalf("the offline error stayed after a successful refresh: %q", e)
	}
}
