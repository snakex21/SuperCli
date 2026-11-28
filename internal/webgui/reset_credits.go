package webgui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"supercli/internal/agent"
	"supercli/internal/llm"
)

// Banked ChatGPT rate-limit resets (after 1.0.42). The statistics panel
// shows each account's count, the nearest expiry and a "use reset" button;
// the chat's usage-limit plaque and a blocked worker card offer the same
// button. A redeem resets the covered windows, so the account's usage is
// refreshed at once and every usage-limit cooldown is cleared (blocked
// workers can resume). Automatic use is opt-in (auto_reset_credits).

type resetCreditsService struct {
	mu sync.Mutex
	// autoDone: account+window reset time already handled automatically,
	// so one window is never reset twice by the automatic path.
	autoDone map[string]bool
	// pending: the redeem id of an automatic redeem without a definitive
	// answer yet, reused on the next attempt (idempotent server side).
	pending map[string]string
	last    *autoResetNotice
	// consume is a test seam (nil: the real account request).
	consume func(ctx context.Context, label, redeemID, creditID string) (llm.CodexResetConsume, error)
	list    func(ctx context.Context, label string) (llm.CodexResetCredits, error)
	views   func() []subscriptionUsageView
}

type autoResetNotice struct {
	At      time.Time `json:"at"`
	Account string    `json:"account"`
	Left    int64     `json:"left"`
}

func (s *resetCreditsService) lastAuto() *autoResetNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return nil
	}
	copy := *s.last
	return &copy
}

func newRedeemID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (e *Engine) listResetCredits(ctx context.Context, label string) (llm.CodexResetCredits, error) {
	if e.resetCredits.list != nil {
		return e.resetCredits.list(ctx, label)
	}
	return llm.ListCodexAccountResetCredits(ctx, e.dataDir, label, e.providerManager().CodexAuthOptions())
}

func (e *Engine) consumeResetCredit(ctx context.Context, label, redeemID, creditID string) (llm.CodexResetConsume, error) {
	if e.resetCredits.consume != nil {
		return e.resetCredits.consume(ctx, label, redeemID, creditID)
	}
	return llm.ConsumeCodexAccountResetCredit(ctx, e.dataDir, label, e.providerManager().CodexAuthOptions(), redeemID, creditID)
}

type resetRedeemResult struct {
	Code         string `json:"code"`
	WindowsReset int64  `json:"windows_reset"`
	Left         int64  `json:"left"`
}

// redeemResetCredit redeems the soonest-expiring available credit of an
// account with redeemID (reuse it to retry the same redeem). After a reset
// the account's usage is refreshed and every usage-limit cooldown cleared.
func (e *Engine) redeemResetCredit(ctx context.Context, label, redeemID string) (resetRedeemResult, error) {
	credits, err := e.listResetCredits(ctx, label)
	if err != nil {
		return resetRedeemResult{}, err
	}
	credit, ok := credits.SoonestExpiring(time.Now())
	if !ok {
		return resetRedeemResult{Code: llm.ResetCreditNoCredit}, nil
	}
	res, err := e.consumeResetCredit(ctx, label, redeemID, credit.ID)
	if err != nil {
		return resetRedeemResult{}, err
	}
	out := resetRedeemResult{Code: res.Code, WindowsReset: res.WindowsReset, Left: credits.AvailableCount}
	if res.Code == llm.ResetCreditReset {
		if out.Left > 0 {
			out.Left--
		}
		agent.ClearUsageLimits()
		if e.resetCredits.consume == nil {
			_, _, _ = llm.RefreshCodexAccountUsageWithOptions(ctx, e.dataDir, label, false, e.providerManager().CodexAuthOptions())
		}
	}
	return out, nil
}

// autoResetCredits redeems a banked reset by itself when the user enabled
// auto_reset_credits: for an account with credits whose covered window has
// less than auto_reset_threshold % remaining (always below 80%), or after a
// usage-limit error (limitHit). At most once per window reset.
func (e *Engine) autoResetCredits(ctx context.Context, limitHit bool) {
	cfg := e.tomlConfig()
	if !cfg.AutoResetCreditsOn() {
		return
	}
	threshold := float64(cfg.AutoResetThresholdPercent())
	now := time.Now()
	views := e.subscriptionUsage
	if e.resetCredits.views != nil {
		views = e.resetCredits.views
	}
	for _, view := range views() {
		if view.ProviderType != "codex" || view.ResetCredits == nil || *view.ResetCredits <= 0 {
			continue
		}
		var low *subscriptionWindow
		for i := range view.Windows {
			w := view.Windows[i]
			if w.RemainingPercent == nil || w.Stale {
				continue
			}
			if rem := *w.RemainingPercent; rem < 80 && (rem < threshold || limitHit) {
				low = &w
				break
			}
		}
		if low == nil {
			continue
		}
		key := view.Account + "|" + low.ID
		if low.ResetsAt != nil {
			key += "|" + low.ResetsAt.UTC().Format(time.RFC3339)
		}
		e.resetCredits.mu.Lock()
		if e.resetCredits.autoDone == nil {
			e.resetCredits.autoDone = map[string]bool{}
			e.resetCredits.pending = map[string]string{}
		}
		if e.resetCredits.autoDone[key] {
			e.resetCredits.mu.Unlock()
			continue
		}
		redeemID := e.resetCredits.pending[key]
		if redeemID == "" {
			redeemID = newRedeemID()
			e.resetCredits.pending[key] = redeemID
		}
		e.resetCredits.mu.Unlock()
		res, err := e.redeemResetCredit(ctx, view.Account, redeemID)
		if err != nil {
			log.Printf("auto reset: account %q: %v (will retry with the same redeem id)", view.Account, err)
			continue
		}
		e.resetCredits.mu.Lock()
		e.resetCredits.autoDone[key] = true
		delete(e.resetCredits.pending, key)
		if res.Code == llm.ResetCreditReset {
			e.resetCredits.last = &autoResetNotice{At: now, Account: view.Account, Left: res.Left}
		}
		e.resetCredits.mu.Unlock()
		log.Printf("auto reset: account %q: %s (windows reset %d, left %d)", view.Account, res.Code, res.WindowsReset, res.Left)
	}
}

// handleResetCredits lists an account's banked resets (lazy: the panel asks
// only for an account with a count above zero).
func (s *Server) handleResetCredits(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	label := strings.TrimSpace(r.URL.Query().Get("account"))
	credits, err := s.eng.listResetCredits(r.Context(), label)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	next := ""
	if c, ok := credits.SoonestExpiring(time.Now()); ok {
		next = c.ExpiresAt
	}
	writeJSON(w, map[string]any{"available_count": credits.AvailableCount, "credits": credits.Credits, "next_expires_at": next})
}

// handleResetCreditRedeem redeems one banked reset after the user's click.
// The browser sends its redeem id and reuses it to retry the same redeem.
func (s *Server) handleResetCreditRedeem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Account         string `json:"account"`
		RedeemRequestID string `json:"redeem_request_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.RedeemRequestID) == "" {
		http.Error(w, "account and redeem_request_id are required", http.StatusBadRequest)
		return
	}
	res, err := s.eng.redeemResetCredit(r.Context(), strings.TrimSpace(req.Account), strings.TrimSpace(req.RedeemRequestID))
	if err != nil {
		http.Error(w, fmt.Sprintf("redeem failed: %v", err), http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}
