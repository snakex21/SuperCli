package webgui

import (
	"bytes"
	"encoding/base64"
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

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
	"supercli/internal/system/browser"
)

// accountsMock is a local mock of the Claude and ChatGPT OAuth and usage
// endpoints: each sign-in issues the next account in names. No real network.
type accountsMock struct {
	*httptest.Server
	mu    sync.Mutex
	names []string
	next  int
}

func newAccountsMock(t *testing.T, names ...string) *accountsMock {
	t.Helper()
	m := &accountsMock{names: names}
	m.Server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.Close)
	return m
}

func (m *accountsMock) take() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := m.names[m.next%len(m.names)]
	m.next++
	return name
}

func fakeJWT(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func (m *accountsMock) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/oauth/authorize": // both providers: straight back with a code
		back, _ := url.Parse(r.URL.Query().Get("redirect_uri"))
		q := back.Query()
		q.Set("code", "code-"+m.take())
		q.Set("state", r.URL.Query().Get("state"))
		back.RawQuery = q.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	case "/v1/oauth/token": // Claude (JSON)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		name := strings.TrimPrefix(fmt.Sprint(body["code"]), "code-")
		if body["grant_type"] != "authorization_code" {
			name = strings.TrimSuffix(fmt.Sprint(body["refresh_token"]), "-refresh")
		}
		fmt.Fprintf(w, `{"access_token":"%s-access","refresh_token":"%s-refresh","expires_in":3600,"account":{"uuid":"%s-uuid","email_address":"%s@example.test"}}`, name, name, name, name)
	case "/oauth/token": // ChatGPT (form)
		_ = r.ParseForm()
		name := strings.TrimPrefix(r.Form.Get("code"), "code-")
		auth := map[string]any{"chatgpt_account_id": name + "-acct", "chatgpt_plan_type": "plus"}
		fmt.Fprintf(w, `{"id_token":%q,"access_token":%q,"refresh_token":"%s-refresh"}`,
			fakeJWT(map[string]any{"email": name + "@example.test", "https://api.openai.com/auth": auth}),
			fakeJWT(map[string]any{"https://api.openai.com/auth": auth}), name)
	case "/api/oauth/usage": // Claude usage per account
		used := 10.0
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer bob") {
			used = 80
		}
		fmt.Fprintf(w, `{"five_hour":{"utilization":%g,"resets_at":%q}}`, used, time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339))
	default:
		http.NotFound(w, r)
	}
}

// followOpenedURL waits until SuperCli "opens" the n-th sign-in page (the dev
// browser log) and loads it, as the user's browser would.
func followOpenedURL(t *testing.T, log string, n int) {
	t.Helper()
	local := func(raw string) bool {
		u, err := url.Parse(raw)
		return err == nil && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		lines := strings.Fields(string(b))
		if len(lines) >= n {
			// Never load a real sign-in page: only the local mock.
			if !local(lines[n-1]) {
				t.Fatalf("sign-in page is not the local mock: %s", lines[n-1])
			}
			resp, err := http.Get(lines[n-1])
			if err != nil {
				t.Fatalf("open sign-in page: %v", err)
			}
			resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("sign-in page %d was never opened", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type apiReply struct {
	Code int
	Body *bytes.Buffer
}

// postJSON/getJSON call a real loopback server (the account endpoints are
// local-only).
func postJSON(t *testing.T, base, path string, body any) apiReply {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(base+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Errorf("POST %s: %v", path, err)
		return apiReply{Body: &bytes.Buffer{}}
	}
	defer resp.Body.Close()
	out := &bytes.Buffer{}
	_, _ = out.ReadFrom(resp.Body)
	return apiReply{Code: resp.StatusCode, Body: out}
}

func getJSON(t *testing.T, base, path string, out any) {
	t.Helper()
	resp, err := http.Get(base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

type claudeAccountsView struct {
	Active   string `json:"active"`
	Accounts []struct {
		Account  string `json:"account"`
		Email    string `json:"email"`
		LoggedIn bool   `json:"logged_in"`
		Active   bool   `json:"active"`
		Usage    *struct {
			Windows []struct {
				UsedPercent *float64 `json:"used_percent"`
			} `json:"windows"`
		} `json:"usage"`
	} `json:"accounts"`
}

// Regression (Konta): a second and third Claude account can be added; adding
// never replaces the first login or changes the account in use; accounts can
// be switched, refreshed and removed.
func TestClaudeSecondAndThirdAccountAddSwitchRemove(t *testing.T) {
	mock := newAccountsMock(t, "alice", "bob", "carol")
	openLog := filepath.Join(t.TempDir(), "open.log")
	t.Setenv(claudeauth.DevAuthBaseEnv, mock.URL)
	t.Setenv(browser.DevOpenLogEnv, openLog)
	srv := newTestServer(t, false)
	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	h := api.URL
	for i, path := range []string{"/api/claude/login", "/api/claude/login?add=1", "/api/claude/login?add=1"} {
		done := make(chan apiReply, 1)
		go func(path string) { done <- postJSON(t, h, path, map[string]any{}) }(path)
		followOpenedURL(t, openLog, i+1)
		if rec := <-done; rec.Code != http.StatusOK {
			t.Fatalf("login %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
	var view claudeAccountsView
	getJSON(t, h, "/api/claude/accounts", &view)
	if len(view.Accounts) != 3 || view.Active != "default" || !view.Accounts[0].Active || view.Accounts[1].Active {
		t.Fatalf("three accounts, the first still active: %+v", view)
	}
	emails := []string{view.Accounts[0].Email, view.Accounts[1].Email, view.Accounts[2].Email}
	if strings.Join(emails, ",") != "alice@example.test,bob@example.test,carol@example.test" {
		t.Fatalf("accounts overwrote each other: %v", emails)
	}
	// Switch to bob; refresh his usage only.
	if rec := postJSON(t, h, "/api/claude/activate", map[string]string{"account": "account-2"}); rec.Code != http.StatusOK {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body)
	}
	if rec := postJSON(t, h, "/api/claude/usage", map[string]string{"account": "account-2"}); rec.Code != http.StatusOK {
		t.Fatalf("usage: %d", rec.Code)
	}
	getJSON(t, h, "/api/claude/accounts", &view)
	if view.Active != "account-2" || !view.Accounts[1].Active || view.Accounts[1].Usage == nil || *view.Accounts[1].Usage.Windows[0].UsedPercent != 80 {
		t.Fatalf("bob active with his usage: %+v", view)
	}
	var active map[string]any
	getJSON(t, h, "/api/claude/account", &active)
	if active["account"] != "account-2" || active["email"] != "bob@example.test" {
		t.Fatalf("the active-account view follows the switch: %v", active)
	}
	// Signing in to bob again under a new label keeps one bob.
	done := make(chan apiReply, 1)
	mock.names, mock.next = []string{"bob"}, 0
	go func() { done <- postJSON(t, h, "/api/claude/login?add=1", map[string]any{}) }()
	followOpenedURL(t, openLog, 4)
	<-done
	getJSON(t, h, "/api/claude/accounts", &view)
	if len(view.Accounts) != 3 || view.Active != "account-2" {
		t.Fatalf("a repeated sign-in duplicated the account: %+v", view)
	}
	// Remove the active account: another one takes over.
	if rec := postJSON(t, h, "/api/claude/logout", map[string]string{"account": "account-2"}); rec.Code != http.StatusOK {
		t.Fatalf("logout: %d", rec.Code)
	}
	getJSON(t, h, "/api/claude/accounts", &view)
	if len(view.Accounts) != 2 || view.Active != "default" {
		t.Fatalf("after removing the active account: %+v", view)
	}
}

// Regression (Konta): the GUI could not add a second ChatGPT account; the
// sign-in only reused labels that already existed. {"add": true} signs in
// a new account next to the saved one.
func TestCodexSecondAccountIsAddedNotOverwritten(t *testing.T) {
	if codexauth.IsHeadless() {
		t.Skip("no desktop session for the OAuth flow")
	}
	mock := newAccountsMock(t, "erin", "frank")
	openLog := filepath.Join(t.TempDir(), "open.log")
	t.Setenv(browser.DevOpenLogEnv, openLog)
	srv := newTestServer(t, false)
	cfg := fmt.Sprintf("[codex_auth]\nissuer = %q\nbackend_url = %q\nclient_id = \"fixture-client\"\n", mock.URL, mock.URL+"/backend")
	if err := os.WriteFile(filepath.Join(srv.eng.dataDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	h := api.URL
	for i, want := range []string{codexauth.DefaultAccount, "account-2"} {
		rec := postJSON(t, h, "/api/codex/login", map[string]any{"add": true})
		var started struct {
			Label   string `json:"label"`
			Started bool   `json:"started"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &started)
		if rec.Code != http.StatusOK || !started.Started || started.Label != want {
			t.Fatalf("add %d: %d %s", i+1, rec.Code, rec.Body)
		}
		followOpenedURL(t, openLog, i+1)
		deadline := time.Now().Add(30 * time.Second)
		for !codexauth.NewManagerFor(srv.eng.dataDir, want, codexauth.Options{}).LoggedIn() {
			if time.Now().After(deadline) {
				t.Fatalf("account %s never saved", want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	labels, _ := codexauth.ListAccounts(srv.eng.dataDir)
	if strings.Join(labels, ",") != "account-2,default" {
		t.Fatalf("accounts: %v", labels)
	}
	first, _ := codexauth.NewManagerFor(srv.eng.dataDir, codexauth.DefaultAccount, codexauth.Options{}).Account()
	second, _ := codexauth.NewManagerFor(srv.eng.dataDir, "account-2", codexauth.Options{}).Account()
	if first.Email != "erin@example.test" || second.Email != "frank@example.test" {
		t.Fatalf("the second sign-in overwrote the first: %+v / %+v", first, second)
	}
	if codexauth.NewAccountLabel(srv.eng.dataDir) != "account-3" {
		t.Fatal("third account label")
	}
}
