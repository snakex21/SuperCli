package llm

import (
	"context"
	"strings"
	"sync"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
)

// Provider type names (config.ProviderCodex / config.ProviderClaude); config
// imports llm, so they are repeated here to avoid an import cycle.
const (
	subscriptionProviderCodex  = "codex"
	subscriptionProviderClaude = "claude"
)

const (
	// SubscriptionRefreshMinInterval bounds automatic quota requests per
	// account, successful or not, so a failing provider is never hammered.
	SubscriptionRefreshMinInterval = 60 * time.Second
	// SubscriptionRefreshMaxAge refreshes an otherwise valid snapshot while the
	// application stays open. Missing, stale or expired snapshots are due at once.
	SubscriptionRefreshMaxAge  = 5 * time.Minute
	subscriptionRefreshTimeout = 30 * time.Second
	// SubscriptionOfflineRetryBase is the first wait after a request that
	// failed for lack of network (authnet.OfflineError); each further offline
	// failure doubles it, up to SubscriptionRefreshMinInterval. So a
	// connection that comes back is noticed within seconds, and a network
	// that stays away is not polled more than once a minute.
	SubscriptionOfflineRetryBase = 5 * time.Second
)

// SubscriptionUsageRefresher is a single-flight, per-account throttled
// background refresh of saved subscription quota snapshots (ChatGPT/Codex and
// Claude). Reading snapshots for display stays network-free; front-ends call
// RefreshDue asynchronously. Failures are silent: the last snapshot is kept
// and is presented as stale. The zero value is ready to use.
type SubscriptionUsageRefresher struct {
	mu      sync.Mutex
	running bool
	last    map[string]time.Time
	// failed: the last automatic refresh of an account failed (short reason),
	// shown under its usage bars; cleared by the next success.
	failed map[string]string
	// offline counts consecutive offline failures per throttle key (the
	// retry backoff); a success or another kind of failure resets it.
	offline map[string]int

	// Test seams; nil uses the wall clock and real account refreshes.
	Now    func() time.Time
	Claude func(ctx context.Context, dataDir string) error
	Codex  func(ctx context.Context, dataDir, label string, opts codexauth.Options) error
}

func (r *SubscriptionUsageRefresher) clock() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *SubscriptionUsageRefresher) noteResult(key string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		delete(r.failed, key)
		return
	}
	if r.failed == nil {
		r.failed = map[string]string{}
	}
	msg := err.Error()
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	r.failed[key] = msg
}

// NoteCodexResult records the outcome of a user-requested ChatGPT/Codex
// refresh (token or usage) of account label: a success clears the error the
// panel shows, a failure replaces it.
func (r *SubscriptionUsageRefresher) NoteCodexResult(label string, err error) {
	r.noteResult("codex:"+label, err)
}

// LastError is the reason the last automatic refresh of a ChatGPT/Codex
// account (by label) failed, "" when it succeeded or never ran.
func (r *SubscriptionUsageRefresher) LastError(label string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed["codex:"+label]
}

// LastClaudeError is LastError for the Claude login `identity`
// (claudeauth.Manager.Identity). Failures are bound to the login they
// happened with: after a new sign-in (possibly in another SuperCli process)
// an error of the previous login, such as "session expired", is never shown.
func (r *SubscriptionUsageRefresher) LastClaudeError(identity string) string {
	if identity == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed["claude:"+identity]
}

// NoteClaudeResult records the outcome of a user-requested Claude refresh or
// sign-in for the login `identity`, so statistics show the latest state; a
// success clears the errors of every earlier login too.
func (r *SubscriptionUsageRefresher) NoteClaudeResult(identity string, err error) {
	if err == nil {
		r.mu.Lock()
		for key := range r.failed {
			if strings.HasPrefix(key, "claude:") {
				delete(r.failed, key)
			}
		}
		r.mu.Unlock()
		return
	}
	r.noteResult("claude:"+identity, err)
}

// retryInterval is the throttle window of key: the minimum interval, or the
// offline backoff after requests that failed for lack of network. r.mu held.
func (r *SubscriptionUsageRefresher) retryInterval(key string) time.Duration {
	n := r.offline[key]
	if n <= 0 {
		return SubscriptionRefreshMinInterval
	}
	wait := SubscriptionOfflineRetryBase << min(n-1, 8)
	if wait > SubscriptionRefreshMinInterval {
		wait = SubscriptionRefreshMinInterval
	}
	return wait
}

// noteAttempt updates the offline backoff of throttle key with err.
func (r *SubscriptionUsageRefresher) noteAttempt(key string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil || !IsAuthOffline(err) {
		delete(r.offline, key)
		return
	}
	if r.offline == nil {
		r.offline = map[string]int{}
	}
	r.offline[key]++
}

// hasFailed reports a remembered failure of failure key: the account is due
// again (within the throttle), so an error is not shown until the snapshot
// happens to age out.
func (r *SubscriptionUsageRefresher) hasFailed(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.failed[key]
	return ok
}

// allow records an attempt for key when it is outside the throttle window.
func (r *SubscriptionUsageRefresher) allow(key string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if last, ok := r.last[key]; ok && !now.Before(last) && now.Sub(last) < r.retryInterval(key) {
		return false
	}
	if r.last == nil {
		r.last = map[string]time.Time{}
	}
	r.last[key] = now
	return true
}

// SubscriptionRefreshDue reports whether a snapshot captured at captured needs
// a new request: missing, stale/expired, forced, or older than MaxAge.
func SubscriptionRefreshDue(captured *time.Time, stale, force bool, now time.Time) bool {
	if captured == nil || captured.IsZero() || stale || force {
		return true
	}
	return now.Sub(*captured) >= SubscriptionRefreshMaxAge || captured.After(now.Add(time.Minute))
}

// RefreshDue refreshes due snapshots of logged-in subscription accounts.
// forceProvider (config.ProviderCodex / config.ProviderClaude, e.g. after a
// finished chat run) refreshes that provider regardless of snapshot age, still
// throttled. busy reports that another refresh was already running.
func (r *SubscriptionUsageRefresher) RefreshDue(ctx context.Context, dataDir string, opts codexauth.Options, forceProvider string) (refreshed, busy bool) {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return false, true
	}
	r.running = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, subscriptionRefreshTimeout)
	defer cancel()
	now := r.clock()

	refreshCodex := r.Codex
	if refreshCodex == nil {
		refreshCodex = func(ctx context.Context, dataDir, label string, opts codexauth.Options) error {
			_, _, err := RefreshCodexAccountUsageWithOptions(ctx, dataDir, label, false, opts)
			return err
		}
	}
	accounts, _, _ := ListCodexAccountUsageWithOptions(dataDir, opts)
	seen := map[string]bool{}
	for _, a := range accounts {
		if ctx.Err() != nil {
			break
		}
		// Unknown identity cannot be refreshed; aliases share one snapshot.
		if !a.LoggedIn || a.AccountID == "" || seen[a.AccountID] {
			continue
		}
		seen[a.AccountID] = true
		var captured *time.Time
		stale := false
		if a.Usage != nil {
			snapshot := a.Usage.At(now)
			captured, stale = snapshot.CapturedAt, snapshot.Stale
		}
		due := SubscriptionRefreshDue(captured, stale, forceProvider == subscriptionProviderCodex, now) || r.hasFailed("codex:"+a.Label)
		if !due || !r.allow("codex:"+a.AccountID, now) {
			continue
		}
		err := refreshCodex(ctx, dataDir, a.Label, opts)
		r.noteAttempt("codex:"+a.AccountID, err)
		if err == nil {
			refreshed = true
			r.noteResult("codex:"+a.Label, nil)
		} else {
			// Silent (no re-render); the next statistics view shows the reason.
			r.noteResult("codex:"+a.Label, err)
		}
	}

	mgr := claudeauth.NewManager(dataDir, claudeauth.Options{})
	if ctx.Err() == nil && mgr.LoggedIn() {
		var captured *time.Time
		stale := false
		if usage := mgr.Usage(); usage != nil {
			snapshot := usage.At(now)
			captured, stale = &snapshot.CapturedAt, snapshot.Stale
			for _, w := range snapshot.Windows {
				stale = stale || w.Stale
			}
		}
		// Throttle and errors are per login: a new sign-in is refreshed at
		// once and never inherits the previous login's failure.
		identity := mgr.Identity()
		due := SubscriptionRefreshDue(captured, stale, forceProvider == subscriptionProviderClaude, now) || r.hasFailed("claude:"+identity)
		if due && r.allow("claude:"+identity, now) {
			refreshClaude := r.Claude
			if refreshClaude == nil {
				refreshClaude = func(ctx context.Context, _ string) error {
					_, err := mgr.RefreshUsage(ctx)
					return err
				}
			}
			err := refreshClaude(ctx, dataDir)
			r.noteAttempt("claude:"+identity, err)
			r.NoteClaudeResult(identity, err)
			if err == nil {
				refreshed = true
			}
		}
	}
	return refreshed, false
}
