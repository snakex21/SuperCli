package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUsageParsesResetCreditCount(t *testing.T) {
	body := []byte(`{"plan_type":"pro","rate_limit":{"allowed":true,"primary_window":{"used_percent":40,"limit_window_seconds":18000,"reset_after_seconds":3600}},"rate_limit_reset_credits":{"available_count":2}}`)
	rl := parseCodexUsageBody(body)
	if !rl.OK || rl.Snapshot == nil || rl.Snapshot.ResetCredits == nil || *rl.Snapshot.ResetCredits != 2 {
		t.Fatalf("reset credits not parsed: %+v", rl.Snapshot)
	}
	none := parseCodexUsageBody([]byte(`{"rate_limit":{"allowed":true}}`))
	if none.Snapshot == nil || none.Snapshot.ResetCredits != nil {
		t.Fatal("a response without the field must leave the count unknown")
	}
}

func TestResetCreditsListParsingAndSoonestExpiring(t *testing.T) {
	var got CodexResetCredits
	raw := `{"credits":[
	  {"id":"c-late","reset_type":"rate_limit","status":"available","granted_at":"2026-11-01T00:00:00Z","expires_at":"2026-12-20T00:00:00Z","title":"Reset"},
	  {"id":"c-used","reset_type":"rate_limit","status":"redeemed","granted_at":"2026-11-01T00:00:00Z","expires_at":"2026-12-01T00:00:00Z"},
	  {"id":"c-soon","reset_type":"rate_limit","status":"available","granted_at":"2026-11-02T00:00:00Z","expires_at":"2026-12-03T00:00:00Z","description":"x"},
	  {"id":"c-forever","reset_type":"rate_limit","status":"available","granted_at":"2026-11-03T00:00:00Z"}
	],"available_count":3}`
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.AvailableCount != 3 || len(got.Credits) != 4 || got.Credits[0].Title != "Reset" {
		t.Fatalf("list = %+v", got)
	}
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	if c, ok := got.SoonestExpiring(now); !ok || c.ID != "c-soon" {
		t.Fatalf("soonest = %+v %v", c, ok)
	}
	if _, ok := (CodexResetCredits{Credits: []CodexResetCredit{{ID: "x", Status: "redeemed"}}}).SoonestExpiring(now); ok {
		t.Fatal("a redeemed credit was offered")
	}
}

// Every reply code is parsed; a retry reuses the same redeem_request_id.
func TestConsumeResetCreditCodesAndIdempotentRetry(t *testing.T) {
	for _, code := range []string{ResetCreditReset, ResetCreditNothingToReset, ResetCreditNoCredit, ResetCreditAlreadyRedeemed} {
		var mu sync.Mutex
		var ids []string
		var credit string
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/wham/rate-limit-reset-credits/consume") || r.Header.Get("Authorization") != "Bearer t" {
				http.Error(w, "bad request", 400)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			calls++
			ids = append(ids, body["redeem_request_id"])
			credit = body["credit_id"]
			first := calls == 1
			mu.Unlock()
			if first {
				http.Error(w, "upstream hiccup", http.StatusBadGateway) // the client retries
				return
			}
			_, _ = w.Write([]byte(`{"code":"` + code + `","windows_reset":2}`))
		}))
		p, err := NewCodex(CodexConfig{BackendURL: srv.URL + "/backend-api/codex", Model: "usage-only", Tokens: &fakeTokens{access: "t"}})
		if err != nil {
			t.Fatal(err)
		}
		const id = "8f5e2a3c-1111-4222-8333-944455556666"
		if _, err := p.ConsumeResetCredit(context.Background(), id, "c-soon"); err == nil {
			t.Fatalf("%s: the failed first attempt must report an error", code)
		}
		res, err := p.ConsumeResetCredit(context.Background(), id, "c-soon")
		srv.Close()
		if err != nil || res.Code != code || res.WindowsReset != 2 {
			t.Fatalf("%s: %+v %v", code, res, err)
		}
		if len(ids) != 2 || ids[0] != id || ids[1] != id || credit != "c-soon" {
			t.Fatalf("%s: retry did not reuse the redeem id: %v credit=%q", code, ids, credit)
		}
	}
}
