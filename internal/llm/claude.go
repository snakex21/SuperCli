package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/rotation"
)

type AnthropicTokenSource interface {
	AccessToken(context.Context, bool) (string, error)
}

// NewClaude uses the native Messages transport with portable OAuth credentials.
// OAuth credentials must never be sent to a configurable proxy or gateway.
//
// Every saved Claude account in the rotation is used: requests spread
// round-robin (a conversation stays on its account while it is healthy) and
// fail over, before any output, to the next account. An account whose
// session needs a new sign-in, whose usage window is used up, or that
// answered 429 is skipped until it can be used again, so it never blocks the
// others. Accounts added, removed or switched off later are picked up on the
// next request, without rebuilding the provider.
func NewClaude(cfg AnthropicConfig, dataDir string) (Provider, error) {
	return newClaudeWithOptions(cfg, dataDir, claudeauth.Options{})
}

func newClaudeWithOptions(cfg AnthropicConfig, dataDir string, opts claudeauth.Options) (Provider, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("Claude requires the SuperCli data directory")
	}
	if cfg.BaseURL != "" && strings.TrimRight(cfg.BaseURL, "/") != claudeauth.BaseURL {
		return nil, fmt.Errorf("Claude account login requires %s", claudeauth.BaseURL)
	}
	pool := &ClaudePool{cfg: cfg, dataDir: dataDir, opts: opts}
	if _, err := pool.current(); err != nil {
		return nil, err
	}
	return pool, nil
}

// claudeAPIBase is where pooled Claude requests go; tests point it at a local
// mock (OAuth credentials are otherwise only ever sent to claudeauth.BaseURL).
var claudeAPIBase = ""

// ClaudePool is the Claude provider over all saved accounts in the rotation.
type ClaudePool struct {
	cfg     AnthropicConfig
	dataDir string
	opts    claudeauth.Options
	mu      sync.Mutex
	key     string
	router  *RouterProvider
}

// claudeMember is one account of the pool: its own token source and its own
// availability (session state, used-up windows).
type claudeMember struct {
	*AnthropicProvider
	mgr *claudeauth.Manager
}

func (m claudeMember) UnavailableUntil(now time.Time) (time.Time, bool) {
	return m.mgr.UnavailableUntil(now)
}

// ClaudeCooldownKey is the account's key in the process-wide cooldown
// registry (llm.AccountCooldown), also read by the account panels.
func ClaudeCooldownKey(label string) string { return "claude:" + label }

// CodexCooldownKey is a ChatGPT account's key in the cooldown registry.
func CodexCooldownKey(label string) string { return "codex:" + label }

// CodexCooldownKeys maps account labels to their cooldown keys.
func CodexCooldownKeys(labels []string) []string {
	out := make([]string, len(labels))
	for i, label := range labels {
		out[i] = CodexCooldownKey(label)
	}
	return out
}

// current is the router over the accounts in the rotation now, rebuilt when
// that set changes (cooldowns are process-wide, so they carry over).
func (p *ClaudePool) current() (*RouterProvider, error) {
	labels, _ := claudeauth.ListAccounts(p.dataDir)
	labels = rotation.Filter(p.dataDir, rotation.Claude, labels)
	if len(labels) == 0 {
		mgr := claudeauth.NewManager(p.dataDir, p.opts)
		if mgr.SessionExpired() {
			return nil, claudeauth.ErrSessionExpired
		}
		return nil, fmt.Errorf("Claude: not logged in; use /login claude")
	}
	key := strings.Join(labels, "\x00")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.router != nil && p.key == key {
		return p.router, nil
	}
	members := make([]Provider, 0, len(labels))
	keys := make([]string, 0, len(labels))
	for _, label := range labels {
		mgr := claudeauth.NewManagerFor(p.dataDir, label, p.opts)
		cfg := p.cfg
		base := claudeAPIBase
		if base == "" {
			base = claudeauth.APIBase()
		}
		cfg.BaseURL, cfg.APIKey, cfg.Tokens = base, "", mgr
		ap, err := NewAnthropic(cfg)
		if err != nil {
			return nil, err
		}
		members = append(members, claudeMember{AnthropicProvider: ap, mgr: mgr})
		keys = append(keys, ClaudeCooldownKey(label))
	}
	router, err := NewRouter(members...)
	if err != nil {
		return nil, err
	}
	router.SetLabels(labels)
	router.SetCooldownKeys(keys)
	p.router, p.key = router, key
	return router, nil
}

func (p *ClaudePool) Name() string { return p.cfg.Model }

func (p *ClaudePool) SupportsVision() bool {
	r, err := p.current()
	if err != nil {
		return false
	}
	if v, ok := r.providers[0].(interface{ SupportsVision() bool }); ok {
		return v.SupportsVision()
	}
	return false
}

// Complete picks the account for this call; an in-flight stream is never
// moved to another account once output started (RouterProvider).
func (p *ClaudePool) Complete(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Delta, error) {
	r, err := p.current()
	if err != nil {
		return nil, err
	}
	return r.Complete(ctx, msgs, tools)
}

// ActiveLabel is the account of the most recent call (HUD/diagnostics).
func (p *ClaudePool) ActiveLabel() string {
	p.mu.Lock()
	r := p.router
	p.mu.Unlock()
	if r == nil {
		return ""
	}
	return r.ActiveLabel()
}

// renewRejectedAnthropicToken renews OAuth credentials after a 401 for the
// bearer token sent in req. Sources that can tell whether the rejected token
// was already replaced (claudeauth.Manager) let parallel requests that failed
// together share one renewal instead of rotating the refresh token N times.
func renewRejectedAnthropicToken(ctx context.Context, req *http.Request, tokens AnthropicTokenSource) error {
	if renewer, ok := tokens.(interface {
		RefreshRejected(context.Context, string) (string, error)
	}); ok {
		_, err := renewer.RefreshRejected(ctx, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		return err
	}
	_, err := tokens.AccessToken(ctx, true)
	return err
}

func applyAnthropicOAuth(ctx context.Context, req *http.Request, tokens AnthropicTokenSource, force bool) error {
	token, err := tokens.AccessToken(ctx, force)
	if err != nil {
		return err
	}
	req.Header.Del("x-api-key")
	req.Header.Set("Authorization", "Bearer "+token)
	beta := req.Header.Get("anthropic-beta")
	for _, feature := range []string{"claude-code-20250219", claudeauth.Beta} {
		if !strings.Contains(","+beta+",", ","+feature+",") {
			if beta != "" {
				beta += ","
			}
			beta += feature
		}
	}
	req.Header.Set("anthropic-beta", beta)
	return nil
}

// The subscription Messages endpoint requires this compatibility preamble and
// a namespace for custom tools. Keep both at the wire boundary: SuperCli's
// instructions, tool dispatcher and saved history retain their own identities.
const claudeOAuthPreamble = "You are Claude Code, Anthropic's official CLI for Claude."

func claudeOAuthToolName(name string, encode bool) string {
	if encode {
		return "custom_" + name
	}
	return strings.TrimPrefix(name, "custom_")
}

func claudeOAuthRequest(body []byte, encode bool) ([]byte, error) {
	var req map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber() // tool arguments may contain integers larger than 2^53
	if err := decoder.Decode(&req); err != nil {
		return nil, err
	}
	var system []any
	switch value := req["system"].(type) {
	case string:
		if value != "" {
			system = []any{map[string]any{"type": "text", "text": value}}
		}
	case []any:
		system = value
	}
	if encode {
		system = append([]any{map[string]any{"type": "text", "text": claudeOAuthPreamble}}, system...)
	} else if len(system) > 0 {
		if block, ok := system[0].(map[string]any); ok && block["text"] == claudeOAuthPreamble {
			system = system[1:]
		}
	}
	if len(system) == 0 {
		delete(req, "system")
	} else {
		req["system"] = system
	}
	rename := func(value any) {
		if block, ok := value.(map[string]any); ok {
			if name, ok := block["name"].(string); ok {
				block["name"] = claudeOAuthToolName(name, encode)
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok {
		for _, tool := range tools {
			rename(tool)
		}
	}
	if choice, ok := req["tool_choice"]; ok {
		rename(choice)
	}
	if messages, ok := req["messages"].([]any); ok {
		for _, value := range messages {
			message, _ := value.(map[string]any)
			if content, ok := message["content"].([]any); ok {
				for _, value := range content {
					if block, ok := value.(map[string]any); ok && block["type"] == "tool_use" {
						rename(block)
					}
				}
			}
		}
	}
	return json.Marshal(req)
}

// ListClaudeModels fetches the authenticated native inventory, including all
// pages. It never substitutes guessed model IDs after an upstream rejection.
func ListClaudeModels(ctx context.Context, dataDir string) ([]string, error) {
	return listClaudeModels(ctx, claudeauth.APIBase(), claudeauth.NewManager(dataDir, claudeauth.Options{}), &http.Client{Timeout: ProviderDiscoveryTimeout})
}

func listClaudeModels(ctx context.Context, base string, tokens AnthropicTokenSource, client *http.Client) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, ProviderDiscoveryTimeout)
	defer cancel()
	var ids []string
	seen := make(map[string]bool)
	cursor := ""
	authRetried := false
	for {
		endpoint := strings.TrimRight(base, "/") + "/models?limit=100"
		if cursor != "" {
			endpoint += "&after_id=" + url.QueryEscape(cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("anthropic-version", anthropicVersion)
		if err := applyAnthropicOAuth(ctx, req, tokens, false); err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("Claude model discovery unavailable: %w", err)
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && !authRetried {
			if err := renewRejectedAnthropicToken(ctx, req, tokens); err != nil {
				return nil, err
			}
			authRetried = true
			continue
		}
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("Claude model discovery rejected (HTTP %d)", resp.StatusCode)
		}
		if readErr != nil {
			return nil, readErr
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return nil, fmt.Errorf("Claude: invalid models response")
		}
		for _, model := range page.Data {
			if model.ID != "" && !seen[model.ID] {
				ids = append(ids, model.ID)
				seen[model.ID] = true
			}
		}
		if !page.HasMore {
			return ids, nil
		}
		if page.LastID == "" || page.LastID == cursor || len(page.Data) == 0 {
			return nil, fmt.Errorf("Claude: invalid models pagination")
		}
		cursor = page.LastID
	}
}
