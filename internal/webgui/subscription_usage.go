package webgui

import (
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/llm"
	"supercli/internal/system/config"
)

type subscriptionWindow struct {
	ID               string     `json:"id"`
	WindowSeconds    int64      `json:"window_seconds"`
	UsedPercent      *float64   `json:"used_percent"`
	RemainingPercent *float64   `json:"remaining_percent"`
	ResetsAt         *time.Time `json:"resets_at"`
	Stale            bool       `json:"stale"`
}

type subscriptionUsageView struct {
	Provider     string               `json:"provider"`
	ProviderType string               `json:"provider_type"`
	Account      string               `json:"account,omitempty"`
	// Plan is the subscription plan when known ("plus", "pro", ...); Error
	// the reason the last background refresh failed (bars then show the
	// last saved snapshot).
	Plan  string `json:"plan,omitempty"`
	Error string `json:"error,omitempty"`
	// ResetCredits: banked rate-limit resets available (nil unknown).
	ResetCredits *int64 `json:"reset_credits,omitempty"`
	// SessionExpired: the account's login can no longer be renewed (Claude);
	// the UI offers a new sign-in instead of a refresh.
	SessionExpired bool                 `json:"session_expired,omitempty"`
	CapturedAt   *time.Time           `json:"captured_at"`
	Windows      []subscriptionWindow `json:"windows"`
}

// These are saved account observations, not a sum or an API-price estimate.
// Rendering statistics must not start a quota request or token refresh.
func (e *Engine) subscriptionUsage() []subscriptionUsageView {
	out := []subscriptionUsageView{}
	accounts, _, _ := llm.ListCodexAccountUsageWithOptions(e.dataDir, e.providerManager().CodexAuthOptions())
	seen := map[string]bool{}
	for _, account := range accounts {
		if !account.LoggedIn {
			continue
		}
		if account.AccountID != "" {
			if seen[account.AccountID] {
				continue
			}
			seen[account.AccountID] = true
		}
		view := subscriptionUsageView{Provider: "ChatGPT", ProviderType: config.ProviderCodex, Account: account.Label, Windows: []subscriptionWindow{},
			Plan: account.PlanType, Error: e.subUsage.LastError(account.Label)}
		if account.Usage != nil {
			snapshot := account.Usage.At(time.Now())
			view.CapturedAt = snapshot.CapturedAt
			view.ResetCredits = snapshot.ResetCredits
			for _, limit := range snapshot.RateLimits {
				if limit.ID != "codex" {
					continue
				}
				for i, w := range []*llm.CodexUsageWindow{limit.Primary, limit.Secondary} {
					if !codexWindowInformative(w) {
						continue
					}
					window := subscriptionWindow{ID: []string{"primary", "secondary"}[i], UsedPercent: w.UsedPercent, RemainingPercent: w.RemainingPercent, Stale: w.Stale}
					if w.WindowSeconds != nil {
						window.WindowSeconds = *w.WindowSeconds
					}
					if w.ResetsAt != nil {
						at := time.Unix(*w.ResetsAt, 0)
						window.ResetsAt = &at
					}
					view.Windows = append(view.Windows, window)
				}
			}
		}
		out = append(out, view)
	}
	mgr := claudeauth.NewManager(e.dataDir, claudeauth.Options{})
	loggedIn := mgr.LoggedIn()
	expired := !loggedIn && mgr.SessionExpired()
	if loggedIn || expired {
		view := subscriptionUsageView{Provider: "Claude", ProviderType: config.ProviderClaude, Windows: []subscriptionWindow{}, Error: e.subUsage.LastClaudeError(mgr.Identity())}
		if expired {
			// Last-known values stay visible (stale) next to a sign-in action.
			view.SessionExpired = true
			view.Error = claudeauth.ErrSessionExpired.Error()
		}
		if usage := mgr.Usage(); usage != nil {
			view.CapturedAt = &usage.CapturedAt
			for _, w := range usage.Windows {
				view.Windows = append(view.Windows, subscriptionWindow{ID: w.ID, WindowSeconds: w.WindowSeconds, UsedPercent: w.UsedPercent, RemainingPercent: w.RemainingPercent, ResetsAt: w.ResetsAt, Stale: w.Stale || expired})
			}
		}
		out = append(out, view)
	}
	return out
}

// codexWindowInformative reports whether a Codex window carries any data. The
// ChatGPT backend returns a placeholder secondary window (used 0 %, window 0
// min, no reset) on plans with a single limit; showing it as a bar without a
// duration or reset only confuses.
func codexWindowInformative(w *llm.CodexUsageWindow) bool {
	return w.Informative()
}
