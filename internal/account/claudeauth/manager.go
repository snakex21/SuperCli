// Package claudeauth keeps Claude OAuth credentials in SuperCli's portable data
// directory. It never reads another application's credentials or a user profile.
package claudeauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"supercli/internal/account/authnet"
	"supercli/internal/system/atomicfile"
	"sync"
	"time"
)

const (
	ClientID     = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	AuthorizeURL = "https://claude.ai/oauth/authorize"
	TokenURL     = "https://platform.claude.com/v1/oauth/token"
	BaseURL      = "https://api.anthropic.com/v1"
	Beta         = "oauth-2025-04-20"
)

type Options struct {
	ClientID     string
	AuthorizeURL string
	TokenURL     string
	HTTPClient   *http.Client
	UsageURL     string
	Language     string
	ReturnURL    string // validated loopback application URL shown after browser login
}

type Tokens struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	AccountID    string    `json:"account_id,omitempty"`
	// Email is the account's address from the token response (display only;
	// empty for logins saved before multi-account support).
	Email   string `json:"email,omitempty"`
	LoginID string `json:"login_id,omitempty"`
	// ReauthRequired: the token endpoint rejected the refresh token. The
	// saved login is kept (usage identity, last snapshot) but no request is
	// made with it until the user signs in again.
	ReauthRequired bool `json:"reauth_required,omitempty"`
}

// ErrSessionExpired: the Claude login can no longer be renewed; only a new
// browser sign-in helps. Callers test it with errors.Is.
var ErrSessionExpired = errors.New("Claude session expired; sign in again (/login claude)")

// refreshRejected is a token-endpoint answer saying the refresh token itself
// is invalid (as opposed to a network failure or a server error).
type refreshRejected struct{ status int }

func (e refreshRejected) Error() string {
	return fmt.Sprintf("Claude: token exchange rejected (HTTP %d); sign in again", e.status)
}

type state struct {
	mu         sync.Mutex
	login      sync.Mutex
	usage      sync.Mutex
	generation uint64
}

var states sync.Map

type Manager struct {
	path      string
	usagePath string
	label     string
	opts      Options
	state     *state
	err       error
}

// DevAuthBaseEnv is a development/test-only override: when set (e.g. to a
// local mock server), the Claude sign-in, token and usage endpoints are
// <base>/oauth/authorize, <base>/v1/oauth/token and <base>/api/oauth/usage
// instead of claude.ai / platform.claude.com / api.anthropic.com.
const DevAuthBaseEnv = "SUPERCLI_DEV_CLAUDE_AUTH_BASE"

// NewManager is the ACTIVE Claude account's manager (see ActiveAccount): every
// caller that does not name an account (model requests, usage, the TUI) uses
// the account the user chose. A single-account installation is unchanged.
func NewManager(dataDir string, opts Options) *Manager {
	return NewManagerFor(dataDir, ActiveAccount(dataDir), opts)
}

// NewManagerFor is the manager of one saved Claude account (label).
func NewManagerFor(dataDir, label string, opts Options) *Manager {
	if base := strings.TrimRight(os.Getenv(DevAuthBaseEnv), "/"); base != "" {
		if opts.AuthorizeURL == "" {
			opts.AuthorizeURL = base + "/oauth/authorize"
		}
		if opts.TokenURL == "" {
			opts.TokenURL = base + "/v1/oauth/token"
		}
		if opts.UsageURL == "" {
			opts.UsageURL = base + "/api/oauth/usage"
		}
	}
	if opts.ClientID == "" {
		opts.ClientID = ClientID
	}
	if opts.AuthorizeURL == "" {
		opts.AuthorizeURL = AuthorizeURL
	}
	if opts.TokenURL == "" {
		opts.TokenURL = TokenURL
	}
	if opts.HTTPClient == nil {
		// A fresh connection per request: after a network outage a pooled,
		// silently dead connection would make every new attempt fail too.
		opts.HTTPClient = authnet.NewClient(30 * time.Second)
	}
	m := &Manager{opts: opts, label: sanitizeLabel(label)}
	if dataDir == "" {
		m.err = fmt.Errorf("Claude login requires the SuperCli data directory")
		m.state = &state{}
		return m
	}
	m.path, m.err = filepath.Abs(authPathFor(dataDir, m.label))
	m.usagePath = usagePathFor(filepath.Dir(m.path), m.label)
	s, _ := states.LoadOrStore(m.path, &state{})
	m.state = s.(*state)
	return m
}

func (m *Manager) load() (Tokens, error) {
	if m.err != nil {
		return Tokens{}, m.err
	}
	b, err := os.ReadFile(m.path)
	if os.IsNotExist(err) {
		return Tokens{}, fmt.Errorf("Claude: not logged in; use /login claude")
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("Claude: read credentials: %w", err)
	}
	var tokens Tokens
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), &tokens); err != nil {
		return Tokens{}, fmt.Errorf("Claude: invalid credentials file")
	}
	if tokens.AccessToken == "" {
		return Tokens{}, fmt.Errorf("Claude: not logged in; use /login claude")
	}
	return tokens, nil
}

func (m *Manager) LoggedIn() bool {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	return err == nil && !t.ReauthRequired && (t.RefreshToken != "" || time.Now().Before(t.ExpiresAt))
}

// SessionExpired reports a saved login that can no longer be renewed: the
// refresh token was rejected, or the access token expired without one.
func (m *Manager) SessionExpired() bool {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	return err == nil && (t.ReauthRequired || (t.RefreshToken == "" && !time.Now().Before(t.ExpiresAt)))
}

// Identity is an opaque, non-secret id of the current login (a hash; ""
// when not logged in). It changes with every new sign-in, so state tied to
// an earlier login (a failed refresh, a snapshot) is recognisably stale.
func (m *Manager) Identity() string {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	if err != nil {
		return ""
	}
	return tokenIdentity(t)
}

// TokenExpiresAt is the saved access token's expiry (zero when not logged in).
func (m *Manager) TokenExpiresAt() time.Time {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	if err != nil {
		return time.Time{}
	}
	return t.ExpiresAt
}

func (m *Manager) save(tokens Tokens) error {
	if m.err != nil {
		return m.err
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0700); err != nil {
		return fmt.Errorf("Claude: create portable credentials directory: %w", err)
	}
	b, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	// One-step replace: a reader never sees the login missing or partial.
	return atomicfile.WriteFile(m.path, b, 0o600)
}

func (m *Manager) Logout() error {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.state.generation++
	_ = os.Remove(m.usagePath)
	err := os.Remove(m.path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// AccessToken serializes refresh across all managers for the same portable
// credential file, including model discovery and simultaneous agent calls.
func (m *Manager) AccessToken(ctx context.Context, force bool) (string, error) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	if err != nil {
		return "", err
	}
	if t.ReauthRequired {
		return "", ErrSessionExpired
	}
	if !force && time.Now().Add(time.Minute).Before(t.ExpiresAt) {
		return t.AccessToken, nil
	}
	return m.refreshLocked(ctx, t)
}

// RefreshRejected renews the access token after the API answered 401 for
// `rejected`. Requests that failed in parallel with the same token share one
// renewal: when the saved token already differs (another caller renewed it)
// and is valid, that token is returned without a second exchange.
func (m *Manager) RefreshRejected(ctx context.Context, rejected string) (string, error) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	if err != nil {
		return "", err
	}
	if t.ReauthRequired {
		return "", ErrSessionExpired
	}
	if t.AccessToken != rejected && time.Now().Add(time.Minute).Before(t.ExpiresAt) {
		return t.AccessToken, nil
	}
	return m.refreshLocked(ctx, t)
}

// refreshLocked exchanges the refresh token; m.state.mu must be held. A
// rejected refresh token marks the login as needing a new sign-in, unless
// another SuperCli process renewed the credentials meanwhile (rotation).
func (m *Manager) refreshLocked(ctx context.Context, t Tokens) (string, error) {
	if t.RefreshToken == "" {
		return "", ErrSessionExpired
	}
	next, err := m.exchange(ctx, map[string]any{
		"grant_type": "refresh_token", "refresh_token": t.RefreshToken, "client_id": m.opts.ClientID,
	})
	var rejected refreshRejected
	if errors.As(err, &rejected) {
		if now, loadErr := m.load(); loadErr == nil && now.RefreshToken != t.RefreshToken && !now.ReauthRequired && time.Now().Before(now.ExpiresAt) {
			return now.AccessToken, nil
		}
		t.ReauthRequired = true
		if saveErr := m.save(t); saveErr != nil {
			return "", saveErr
		}
		return "", ErrSessionExpired
	}
	if err != nil {
		return "", err
	}
	if next.RefreshToken == "" {
		next.RefreshToken = t.RefreshToken
	}
	next.LoginID = t.LoginID
	if next.AccountID == "" {
		next.AccountID = t.AccountID
	}
	if next.Email == "" {
		next.Email = t.Email
	}
	if next.LoginID == "" {
		next.LoginID = "sha256:" + tokenIdentity(t)
	}
	if err := m.save(next); err != nil {
		return "", err
	}
	return next.AccessToken, nil
}

func (m *Manager) exchange(ctx context.Context, payload map[string]any) (Tokens, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return Tokens{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.opts.TokenURL, bytes.NewReader(b))
	if err != nil {
		return Tokens{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		// No network is not a rejected login: the saved login stays usable
		// and the next attempt is a real new request (authnet).
		return Tokens{}, authnet.FromTransport(ctx, "Claude", "the login could not be renewed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Token responses may echo secrets; never put their body in logs or UI.
		// Only the OAuth error code is read, to tell an invalid refresh token
		// (sign in again) from a temporary server problem (retry later).
		var oauthErr struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&oauthErr)
		if resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode == http.StatusBadRequest && oauthErr.Error == "invalid_grant") {
			return Tokens{}, refreshRejected{status: resp.StatusCode}
		}
		return Tokens{}, fmt.Errorf("Claude: token exchange failed (HTTP %d); try again later", resp.StatusCode)
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Account      struct {
			UUID  string `json:"uuid"`
			Email string `json:"email_address"`
		} `json:"account"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil || result.AccessToken == "" || result.ExpiresIn <= 0 || result.ExpiresIn > 366*24*60*60 {
		return Tokens{}, fmt.Errorf("Claude: invalid token response")
	}
	return Tokens{AccessToken: result.AccessToken, RefreshToken: result.RefreshToken, AccountID: result.Account.UUID, Email: result.Account.Email, ExpiresAt: time.Now().Add(time.Duration(result.ExpiresIn) * time.Second)}, nil
}
