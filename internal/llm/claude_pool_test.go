package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/rotation"
)

// saveClaudeAccount writes a saved login for label (no network).
func saveClaudeAccount(t *testing.T, dir, label, token string, expired bool) {
	t.Helper()
	name := "claude-auth.json"
	if label != claudeauth.DefaultAccount {
		name = "claude-auth-" + label + ".json"
	}
	b, _ := json.Marshal(claudeauth.Tokens{AccessToken: token, RefreshToken: token + "-refresh", ExpiresAt: time.Now().Add(time.Hour), ReauthRequired: expired})
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// claudeMessagesMock answers /v1/messages per bearer token: "limited"
// answers 429 with Retry-After, any other token streams one text reply.
type claudeMessagesMock struct {
	mu    sync.Mutex
	calls map[string]int
}

func (m *claudeMessagesMock) count(token string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[token]
}

func newClaudeMessagesMock(t *testing.T) *claudeMessagesMock {
	t.Helper()
	m := &claudeMessagesMock{calls: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		m.mu.Lock()
		m.calls[token]++
		m.mu.Unlock()
		if token == "limited" {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"limit"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"from %s\"}}\n\n", token)
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(server.Close)
	saved := claudeAPIBase
	claudeAPIBase = server.URL + "/v1"
	t.Cleanup(func() { claudeAPIBase = saved })
	return m
}

func claudeReply(t *testing.T, p Provider, ctx context.Context) string {
	t.Helper()
	ch, err := p.Complete(ctx, []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for d := range ch {
		if d.Err != nil {
			t.Fatal(d.Err)
		}
		text.WriteString(d.Content)
	}
	return text.String()
}

// Three Claude accounts: one healthy, one rate-limited (429 + Retry-After),
// one whose session needs a new sign-in. Every request succeeds; the
// limited account fails over before any output and is then skipped until its
// reset; the expired one is never called and never blocks the others.
func TestClaudePoolRotatesAndFailsOver(t *testing.T) {
	dir := t.TempDir()
	mock := newClaudeMessagesMock(t)
	saveClaudeAccount(t, dir, claudeauth.DefaultAccount, "healthy", false)
	saveClaudeAccount(t, dir, "account-2", "limited", false)
	saveClaudeAccount(t, dir, "account-3", "expired", true)
	t.Cleanup(func() {
		accountCooldowns.Delete(ClaudeCooldownKey("account-2"))
	})
	p, err := NewClaude(AnthropicConfig{Model: "claude-test"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if got := claudeReply(t, p, context.Background()); got != "from healthy" {
			t.Fatalf("request %d answered %q", i+1, got)
		}
	}
	if mock.count("limited") != 1 {
		t.Fatalf("the limited account was asked %d times; want once, then skipped until its reset", mock.count("limited"))
	}
	if mock.count("expired") != 0 {
		t.Fatal("an account that needs a new sign-in was used")
	}
	if until, ok := AccountCooldown(ClaudeCooldownKey("account-2"), time.Now()); !ok || until.Before(time.Now().Add(100*time.Second)) {
		t.Fatalf("limited account cooldown %v %v (want ~120 s from Retry-After)", until, ok)
	}
	// Its reset passed: it is back in the rotation.
	NoteAccountCooldown(ClaudeCooldownKey("account-2"), time.Now().Add(-time.Second))
	saveClaudeAccount(t, dir, "account-2", "second", false)
	seen := map[string]int{}
	for i := 0; i < 4; i++ {
		seen[claudeReply(t, p, context.Background())]++
	}
	if seen["from healthy"] != 2 || seen["from second"] != 2 {
		t.Fatalf("independent requests do not spread across healthy accounts: %v", seen)
	}
	// One conversation stays on its account (its cached prefix) while healthy.
	conv := WithOpenCodeSession(context.Background(), "conversation-1")
	first := claudeReply(t, p, conv)
	for i := 0; i < 3; i++ {
		if got := claudeReply(t, p, conv); got != first {
			t.Fatalf("a conversation moved from %q to %q while healthy", first, got)
		}
	}
	// An account switched off in Accounts leaves the rotation at once.
	off := "account-2"
	if first == "from healthy" {
		off = claudeauth.DefaultAccount
	}
	if err := rotation.SetExcluded(dir, rotation.Claude, off, true); err != nil {
		t.Fatal(err)
	}
	if got := claudeReply(t, p, conv); got == first {
		t.Fatalf("a switched-off account still answered: %q", got)
	}
}

// Every account limited or signed out: a clear error naming when the first
// one is available again, not a hang.
func TestClaudePoolAllUnavailable(t *testing.T) {
	dir := t.TempDir()
	newClaudeMessagesMock(t)
	saveClaudeAccount(t, dir, claudeauth.DefaultAccount, "expired", true)
	saveClaudeAccount(t, dir, "account-2", "limited", false)
	t.Cleanup(func() { accountCooldowns.Delete(ClaudeCooldownKey("account-2")) })
	p, err := NewClaude(AnthropicConfig{Model: "claude-test"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Complete(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err == nil {
		for d := range ch {
			if d.Err != nil {
				err = d.Err
			}
		}
	}
	if err == nil {
		t.Fatal("a request succeeded with no usable account")
	}
	_, err = p.Complete(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "available again at") {
		t.Fatalf("second request: %v", err)
	}
}
