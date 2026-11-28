package webgui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"supercli/internal/agent"
	"supercli/internal/llm"
)

type fakeResetCredits struct {
	mu        sync.Mutex
	available int64
	consumed  []string // redeem ids
	credits   []string // credit ids
	code      string
}

func installFakeResetCredits(e *Engine, f *fakeResetCredits, remaining float64, credits int64) {
	f.available = credits
	reset := time.Now().Add(2 * time.Hour)
	e.resetCredits.views = func() []subscriptionUsageView {
		f.mu.Lock()
		n := f.available
		f.mu.Unlock()
		rem, used := remaining, 100-remaining
		return []subscriptionUsageView{{Provider: "ChatGPT", ProviderType: "codex", Account: "work", ResetCredits: &n,
			Windows: []subscriptionWindow{{ID: "primary", WindowSeconds: 18000, RemainingPercent: &rem, UsedPercent: &used, ResetsAt: &reset}}}}
	}
	e.resetCredits.list = func(context.Context, string) (llm.CodexResetCredits, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var out llm.CodexResetCredits
		out.AvailableCount = f.available
		for i := int64(0); i < f.available; i++ {
			out.Credits = append(out.Credits, llm.CodexResetCredit{ID: "c" + string(rune('a'+i)), Status: "available", ExpiresAt: time.Now().Add(time.Duration(i+1) * 24 * time.Hour).UTC().Format(time.RFC3339)})
		}
		return out, nil
	}
	e.resetCredits.consume = func(_ context.Context, _ string, redeemID, creditID string) (llm.CodexResetConsume, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.consumed = append(f.consumed, redeemID)
		f.credits = append(f.credits, creditID)
		code := f.code
		if code == "" {
			code = llm.ResetCreditReset
		}
		if code == llm.ResetCreditReset && f.available > 0 {
			f.available--
		}
		return llm.CodexResetConsume{Code: code, WindowsReset: 2}, nil
	}
}

func setAutoReset(t *testing.T, e *Engine, toml string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.DataDir(), "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAutoResetIsOffByDefaultAndNeverFiresOff(t *testing.T) {
	srv := newTestServer(t, false)
	f := &fakeResetCredits{}
	installFakeResetCredits(srv.eng, f, 3, 2) // 3% left, 2 credits
	srv.eng.autoResetCredits(context.Background(), false)
	srv.eng.autoResetCredits(context.Background(), true) // a usage-limit error too
	if len(f.consumed) != 0 {
		t.Fatalf("auto reset fired while off: %v", f.consumed)
	}
	if srv.eng.tomlConfig().AutoResetCreditsOn() {
		t.Fatal("auto_reset_credits is on by default")
	}
}

func TestAutoResetFiresOnceBelowThresholdAndRespects80(t *testing.T) {
	srv := newTestServer(t, false)
	setAutoReset(t, srv.eng, "auto_reset_credits = true\nauto_reset_threshold = 10\n")
	f := &fakeResetCredits{}
	installFakeResetCredits(srv.eng, f, 50, 2) // 50% left: above the threshold
	srv.eng.autoResetCredits(context.Background(), false)
	if len(f.consumed) != 0 {
		t.Fatal("fired above the threshold")
	}
	installFakeResetCredits(srv.eng, f, 85, 2) // 85% left: a reset cannot work
	srv.eng.autoResetCredits(context.Background(), true)
	if len(f.consumed) != 0 {
		t.Fatal("fired with 80% or more remaining")
	}
	installFakeResetCredits(srv.eng, f, 4, 2) // 4% left
	for i := 0; i < 3; i++ {
		srv.eng.autoResetCredits(context.Background(), false)
	}
	if len(f.consumed) != 1 || f.credits[0] != "ca" {
		t.Fatalf("auto reset fired %d times (credits %v), want once on the soonest-expiring", len(f.consumed), f.credits)
	}
	if n := srv.eng.resetCredits.lastAuto(); n == nil || n.Left != 1 || n.Account != "work" {
		t.Fatalf("auto reset notice = %+v", n)
	}
}

// A click redeems, clears the usage-limit cooldown (blocked workers can be
// resumed) and reports each reply code; the browser's redeem id is used.
func TestRedeemClearsCooldownAndReportsCodes(t *testing.T) {
	srv := newTestServer(t, false)
	for _, code := range []string{llm.ResetCreditReset, llm.ResetCreditNothingToReset, llm.ResetCreditNoCredit, llm.ResetCreditAlreadyRedeemed} {
		f := &fakeResetCredits{code: code}
		installFakeResetCredits(srv.eng, f, 0, 2)
		agent.NoteUsageLimitForTest("gpt-5-codex", time.Now().Add(time.Hour))
		rec := httptest.NewRecorder()
		srv.handleResetCreditRedeem(rec, httptest.NewRequest(http.MethodPost, "/api/subscription/reset-credits/redeem",
			strings.NewReader(`{"account":"work","redeem_request_id":"11111111-2222-4333-8444-555555555555"}`)))
		var res resetRedeemResult
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Code != code {
			t.Fatalf("%s: %d %s", code, rec.Code, rec.Body.String())
		}
		if len(f.consumed) != 1 || f.consumed[0] != "11111111-2222-4333-8444-555555555555" {
			t.Fatalf("%s: redeem id %v", code, f.consumed)
		}
		cleared := len(agent.UsageLimits(time.Now())) == 0
		if (code == llm.ResetCreditReset) != cleared {
			t.Fatalf("%s: cooldown cleared=%v", code, cleared)
		}
		agent.ClearUsageLimits()
	}
}
