package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"supercli/internal/account/codexauth"
)

// Banked rate-limit resets ("reset credits") of a ChatGPT account, as the
// Codex client reads and redeems them (openai/codex backend-client
// rate_limit_resets.rs / types.rs):
//
//	GET  {backend-api}/wham/rate-limit-reset-credits
//	     -> {credits:[{id,reset_type,status,granted_at,expires_at?,title?,description?}], available_count}
//	POST {backend-api}/wham/rate-limit-reset-credits/consume
//	     {redeem_request_id, credit_id?} -> {code, windows_reset}
//
// A redeem is never automatic: only the user's click in the panel calls it.

// CodexResetCredit is one banked reset.
type CodexResetCredit struct {
	ID          string `json:"id"`
	ResetType   string `json:"reset_type"`
	Status      string `json:"status"`
	GrantedAt   string `json:"granted_at"`
	ExpiresAt   string `json:"expires_at,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

// CodexResetCredits is the list response.
type CodexResetCredits struct {
	Credits        []CodexResetCredit `json:"credits"`
	AvailableCount int64              `json:"available_count"`
}

// Consume reply codes.
const (
	ResetCreditReset           = "reset"
	ResetCreditNothingToReset  = "nothing_to_reset"
	ResetCreditNoCredit        = "no_credit"
	ResetCreditAlreadyRedeemed = "already_redeemed"
)

// CodexResetConsume is the consume response.
type CodexResetConsume struct {
	Code         string `json:"code"`
	WindowsReset int64  `json:"windows_reset"`
}

func resetCreditsURL(backendURL string) string {
	base := strings.TrimRight(backendURL, "/")
	if strings.Contains(base, "/backend-api") {
		return strings.TrimSuffix(base, "/codex") + "/wham/rate-limit-reset-credits"
	}
	return base + "/api/codex/rate-limit-reset-credits"
}

// Available reports whether a credit can still be redeemed.
func (c CodexResetCredit) Available(now time.Time) bool {
	if status := strings.ToLower(strings.TrimSpace(c.Status)); status != "" && status != "available" {
		return false
	}
	if at, err := time.Parse(time.RFC3339, c.ExpiresAt); err == nil && !at.After(now) {
		return false
	}
	return true
}

// SoonestExpiring is the available credit that expires first (one without an
// expiry comes last); ok=false when none is available.
func (r CodexResetCredits) SoonestExpiring(now time.Time) (CodexResetCredit, bool) {
	var avail []CodexResetCredit
	for _, c := range r.Credits {
		if c.Available(now) {
			avail = append(avail, c)
		}
	}
	if len(avail) == 0 {
		return CodexResetCredit{}, false
	}
	expiry := func(c CodexResetCredit) time.Time {
		if at, err := time.Parse(time.RFC3339, c.ExpiresAt); err == nil {
			return at
		}
		return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	sort.SliceStable(avail, func(i, j int) bool { return expiry(avail[i]).Before(expiry(avail[j])) })
	return avail[0], true
}

// codexAccountRequest sends one authorized request for a pooled account with
// the usage request's headers, refreshing the token once on a 401.
func (p *CodexProvider) codexAccountRequest(ctx context.Context, method, url string, body []byte) ([]byte, error) {
	if p.cfg.Tokens == nil {
		return nil, fmt.Errorf("codex: no token source")
	}
	access, accountID, err := p.cfg.Tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("codex: could not obtain access token")
	}
	for attempt := 1; ; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, url, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("OpenAI-Beta", "responses=experimental")
		req.Header.Set("originator", "codex_cli_go")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if accountID != "" {
			req.Header.Set("chatgpt-account-id", accountID)
		}
		resp, err := p.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("http: %w", err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			return data, readErr
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 1 {
			if access, err = p.cfg.Tokens.Refresh(ctx); err != nil {
				return nil, fmt.Errorf("codex auth expired and refresh failed")
			}
			if access, accountID, err = p.cfg.Tokens.Token(ctx); err != nil {
				return nil, fmt.Errorf("codex: token unavailable after refresh")
			}
			continue
		}
		return nil, fmt.Errorf("codex: http %d", resp.StatusCode)
	}
}

// ListResetCredits reads the account's banked resets.
func (p *CodexProvider) ListResetCredits(ctx context.Context) (CodexResetCredits, error) {
	data, err := p.codexAccountRequest(ctx, http.MethodGet, resetCreditsURL(p.cfg.BackendURL), nil)
	if err != nil {
		return CodexResetCredits{}, err
	}
	var out CodexResetCredits
	if err := json.Unmarshal(data, &out); err != nil {
		return CodexResetCredits{}, fmt.Errorf("codex reset credits: unexpected JSON shape")
	}
	return out, nil
}

// ConsumeResetCredit redeems one banked reset. redeemRequestID must be kept
// and reused for a retry of the same redeem (the server is idempotent on
// it); creditID "" lets the server pick.
func (p *CodexProvider) ConsumeResetCredit(ctx context.Context, redeemRequestID, creditID string) (CodexResetConsume, error) {
	if strings.TrimSpace(redeemRequestID) == "" {
		return CodexResetConsume{}, fmt.Errorf("codex reset credits: redeem_request_id is required")
	}
	req := map[string]string{"redeem_request_id": redeemRequestID}
	if creditID != "" {
		req["credit_id"] = creditID
	}
	body, _ := json.Marshal(req)
	data, err := p.codexAccountRequest(ctx, http.MethodPost, resetCreditsURL(p.cfg.BackendURL)+"/consume", body)
	if err != nil {
		return CodexResetConsume{}, err
	}
	var out CodexResetConsume
	if err := json.Unmarshal(data, &out); err != nil || out.Code == "" {
		return CodexResetConsume{}, fmt.Errorf("codex reset credits: unexpected JSON shape")
	}
	return out, nil
}

// codexAccountProvider builds a usage-only provider for a pooled account.
func codexAccountProvider(dataDir, label string, opts codexauth.Options) (*CodexProvider, error) {
	label = strings.ToLower(strings.TrimSpace(label))
	if label == "" {
		label = codexauth.DefaultAccount
	}
	mgr := codexauth.NewManagerFor(dataDir, label, opts)
	if mgr.Label() != label {
		return nil, fmt.Errorf("codex: invalid account label")
	}
	info, err := mgr.Account()
	if err != nil || !info.LoggedIn || info.AccountID == "" {
		return nil, fmt.Errorf("codex: account is not logged in")
	}
	return NewCodex(CodexConfig{Model: "usage-only", Tokens: mgr, BackendURL: mgr.Options().BackendURL, DataDir: dataDir, AccountID: info.AccountID})
}

// ListCodexAccountResetCredits reads a pooled account's banked resets.
func ListCodexAccountResetCredits(ctx context.Context, dataDir, label string, opts codexauth.Options) (CodexResetCredits, error) {
	p, err := codexAccountProvider(dataDir, label, opts)
	if err != nil {
		return CodexResetCredits{}, err
	}
	defer p.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return p.ListResetCredits(ctx)
}

// ConsumeCodexAccountResetCredit redeems a pooled account's banked reset.
func ConsumeCodexAccountResetCredit(ctx context.Context, dataDir, label string, opts codexauth.Options, redeemRequestID, creditID string) (CodexResetConsume, error) {
	p, err := codexAccountProvider(dataDir, label, opts)
	if err != nil {
		return CodexResetConsume{}, err
	}
	defer p.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return p.ConsumeResetCredit(ctx, redeemRequestID, creditID)
}
