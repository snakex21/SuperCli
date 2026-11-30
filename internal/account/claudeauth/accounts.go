package claudeauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Several Claude accounts, stored like the Codex ones:
//
//   - the default account keeps the classic files claude-auth.json and
//     claude-usage.json, so an installation from before multi-account
//     support keeps its login as "default" without signing in again;
//   - another account <label> uses claude-auth-<label>.json and
//     claude-usage-<label>.json;
//   - claude-active.json names the account used for requests. Without it
//     (old installations) the default account is active, so the account in
//     use does not change on update.

// DefaultAccount is the label of the classic single-account login.
const DefaultAccount = "default"

const activeFile = "claude-active.json"

// sanitizeLabel keeps a label safe as a file name fragment ([a-z0-9_-]);
// empty or invalid means the default account.
func sanitizeLabel(label string) string {
	label = strings.ToLower(strings.TrimSpace(label))
	if label == "" || label == DefaultAccount {
		return DefaultAccount
	}
	var b strings.Builder
	for _, r := range label {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 || b.Len() > 40 {
		return DefaultAccount
	}
	return b.String()
}

func authPathFor(dataDir, label string) string {
	if label = sanitizeLabel(label); label == DefaultAccount {
		return filepath.Join(dataDir, "claude-auth.json")
	}
	return filepath.Join(dataDir, "claude-auth-"+label+".json")
}

func usagePathFor(dir, label string) string {
	if label = sanitizeLabel(label); label == DefaultAccount {
		return filepath.Join(dir, "claude-usage.json")
	}
	return filepath.Join(dir, "claude-usage-"+label+".json")
}

// Label is the account this manager reads and writes.
func (m *Manager) Label() string { return m.label }

// Email is the saved account's address ("" when unknown or not logged in).
func (m *Manager) Email() string {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	if err != nil {
		return ""
	}
	return t.Email
}

// ListAccounts returns the labels of all saved Claude accounts, the default
// first, then the others in name order.
func ListAccounts(dataDir string) ([]string, error) {
	if dataDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("claudeauth: list accounts: %w", err)
	}
	var labels []string
	hasDefault := false
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		if name == "claude-auth.json" {
			hasDefault = true
			continue
		}
		if strings.HasPrefix(name, "claude-auth-") && strings.HasSuffix(name, ".json") {
			label := strings.TrimSuffix(strings.TrimPrefix(name, "claude-auth-"), ".json")
			if label != "" && label != DefaultAccount && sanitizeLabel(label) == label {
				labels = append(labels, label)
			}
		}
	}
	sort.Strings(labels)
	if hasDefault {
		labels = append([]string{DefaultAccount}, labels...)
	}
	return labels, nil
}

// ActiveAccount is the account used for requests: the saved choice when that
// account still exists, else the default account when saved, else the first
// saved account, else the default label (where a first login goes).
func ActiveAccount(dataDir string) string {
	if dataDir == "" {
		return DefaultAccount
	}
	labels, _ := ListAccounts(dataDir)
	var saved struct {
		Label string `json:"label"`
	}
	if b, err := os.ReadFile(filepath.Join(dataDir, activeFile)); err == nil && json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), &saved) == nil {
		want := sanitizeLabel(saved.Label)
		for _, label := range labels {
			if label == want {
				return label
			}
		}
	}
	if len(labels) == 0 {
		return DefaultAccount
	}
	return labels[0]
}

// SetActiveAccount makes a saved account the one used for requests.
func SetActiveAccount(dataDir, label string) error {
	label = sanitizeLabel(label)
	if _, err := os.Stat(authPathFor(dataDir, label)); err != nil {
		return fmt.Errorf("Claude: no saved account %q", label)
	}
	b, _ := json.Marshal(map[string]string{"label": label})
	tmp, err := os.CreateTemp(dataDir, ".claude-active-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dataDir, activeFile))
}

// NewAccountLabel is the label for one more account: the default label when
// no account is saved yet (a first login keeps the classic file), else the
// first free "account-N".
func NewAccountLabel(dataDir string) string {
	labels, _ := ListAccounts(dataDir)
	if len(labels) == 0 {
		return DefaultAccount
	}
	taken := map[string]bool{}
	for _, l := range labels {
		taken[l] = true
	}
	for n := 2; ; n++ {
		if label := "account-" + strconv.Itoa(n); !taken[label] {
			return label
		}
	}
}

// ActiveTokens is a token source that uses the account active at the time of
// each call, so switching accounts takes effect for the next request without
// rebuilding the provider.
type ActiveTokens struct {
	DataDir string
	Options Options // endpoints and client (zero = the real Claude ones)
}

func (a ActiveTokens) manager() *Manager { return NewManager(a.DataDir, a.Options) }

func (a ActiveTokens) AccessToken(ctx context.Context, force bool) (string, error) {
	return a.manager().AccessToken(ctx, force)
}

// RefreshRejected renews the account the rejected token belongs to (the
// active account may have changed while the request ran).
func (a ActiveTokens) RefreshRejected(ctx context.Context, rejected string) (string, error) {
	return a.ownerOf(rejected).RefreshRejected(ctx, rejected)
}

// ObserveUsageHeaders records quota headers on the account whose token the
// request used.
func (a ActiveTokens) ObserveUsageHeaders(headers http.Header, accessToken string) {
	a.ownerOf(accessToken).ObserveUsageHeaders(headers, accessToken)
}

func (a ActiveTokens) ownerOf(accessToken string) *Manager {
	labels, _ := ListAccounts(a.DataDir)
	for _, label := range labels {
		m := NewManagerFor(a.DataDir, label, a.Options)
		m.state.mu.Lock()
		t, err := m.load()
		m.state.mu.Unlock()
		if err == nil && t.AccessToken == accessToken {
			return m
		}
	}
	return a.manager()
}

// AccountUUID is the Claude account id of the saved login ("" if unknown).
func (m *Manager) AccountUUID() string {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	t, err := m.load()
	if err != nil {
		return ""
	}
	return t.AccountID
}

// MoveTo saves this account's login into dst (replacing dst's login and
// dropping dst's usage snapshot of the old login) and removes this account.
func (m *Manager) MoveTo(dst *Manager) error {
	if m.err != nil || dst.err != nil || m.path == dst.path {
		return fmt.Errorf("Claude: cannot move the login")
	}
	m.state.mu.Lock()
	t, err := m.load()
	m.state.mu.Unlock()
	if err != nil {
		return err
	}
	dst.state.mu.Lock()
	dst.state.generation++
	_ = os.Remove(dst.usagePath)
	err = dst.save(t)
	dst.state.mu.Unlock()
	if err != nil {
		return err
	}
	if usage, readErr := os.ReadFile(m.usagePath); readErr == nil {
		_ = os.WriteFile(dst.usagePath, usage, 0o600)
	}
	return m.Logout()
}

// UnavailableUntil reports whether the account cannot take requests now: no
// usable login (signed out, or a session that needs a new sign-in; until is
// zero), or a saved usage window that is used up (until its reset).
func (m *Manager) UnavailableUntil(now time.Time) (time.Time, bool) {
	if !m.LoggedIn() {
		return time.Time{}, true
	}
	usage := m.Usage()
	if usage == nil {
		return time.Time{}, false
	}
	var until time.Time
	for _, w := range usage.Windows {
		if w.UsedPercent == nil || *w.UsedPercent < 100 || w.ResetsAt == nil || !w.ResetsAt.After(now) {
			continue
		}
		if w.ResetsAt.After(until) {
			until = *w.ResetsAt
		}
	}
	return until, !until.IsZero()
}

// APIBase is where Claude API requests (messages, models) go: BaseURL, or
// <base>/v1 of the development/test mock named by DevAuthBaseEnv, so a test
// that signs in against a mock never sends a request to the real API.
func APIBase() string {
	if base := strings.TrimRight(os.Getenv(DevAuthBaseEnv), "/"); base != "" {
		return base + "/v1"
	}
	return BaseURL
}
