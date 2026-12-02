package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockCodexBackend serves a /models catalog and records /responses bodies
// and headers. Never the real ChatGPT backend.
type mockCodexBackend struct {
	mu      sync.Mutex
	bodies  []string
	headers []http.Header
}

func (m *mockCodexBackend) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[
				{"slug":"fast-capable","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				 "service_tiers":[{"id":"priority","name":"Fast","description":"2x speed, increased usage"}]},
				{"slug":"no-tiers","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				 "service_tiers":[],"additional_speed_tiers":[]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			body, _ := io.ReadAll(r.Body)
			m.mu.Lock()
			m.bodies = append(m.bodies, string(body))
			m.headers = append(m.headers, r.Header.Clone())
			m.mu.Unlock()
			codexSSE(w,
				`{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (m *mockCodexBackend) last(t *testing.T) (map[string]any, http.Header, string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.bodies) == 0 {
		t.Fatal("no request reached the mock backend")
	}
	raw := m.bodies[len(m.bodies)-1]
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("request body is not JSON: %v", err)
	}
	return body, m.headers[len(m.headers)-1], raw
}

func fastCompleteOnce(t *testing.T, p Provider) {
	t.Helper()
	ch, err := p.Complete(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("stream: %v", d.Err)
		}
	}
}

func withFastModels(t *testing.T, models ...string) {
	t.Helper()
	old := CodexFastModels()
	SetCodexFastModels(models)
	t.Cleanup(func() { SetCodexFastModels(old) })
}

// Fast mode sends "service_tier":"priority" and codex-rs's routing hint only
// when it is on for a model whose catalog offers the priority tier; it is
// absent otherwise (off, a model without the tier, the standard Responses API).
func TestCodexFastModeServiceTierOnTheWire(t *testing.T) {
	backend := &mockCodexBackend{}
	srv := backend.server(t)
	tokens := &fakeTokens{access: "test-token", accountID: "test-account"}
	models, err := ListCodexModels(context.Background(), CodexCatalogConfig{BackendURL: srv.URL, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	RegisterCodexModels(NewCapabilityRegistry(), "codex", srv.URL, models)
	if tier, ok := CodexFastSupport("fast-capable"); !ok || tier.Description != "2x speed, increased usage" {
		t.Fatalf("catalog support = %+v %v", tier, ok)
	}
	if _, ok := CodexFastSupport("no-tiers"); ok {
		t.Fatal("a model whose catalog lists no priority tier must not offer fast mode")
	}
	provider := func(model string, standard bool) Provider {
		p, err := NewCodex(CodexConfig{BackendURL: srv.URL, Model: model, Tokens: tokens, StandardResponsesAPI: standard})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("off", func(t *testing.T) {
		withFastModels(t)
		fastCompleteOnce(t, provider("fast-capable", false))
		body, header, raw := backend.last(t)
		if _, ok := body["service_tier"]; ok || strings.Contains(raw, "service_tier") || header.Get("x-codex-routing-hint") != "" {
			t.Fatalf("fast off sent a tier: %s / %q", raw, header.Get("x-codex-routing-hint"))
		}
		if state := ProviderFastModeState(provider("fast-capable", false)); !state.Supported || state.On {
			t.Fatalf("state = %+v", state)
		}
	})
	t.Run("on", func(t *testing.T) {
		withFastModels(t)
		SetCodexFastMode("fast-capable", true)
		fastCompleteOnce(t, provider("fast-capable", false))
		body, header, raw := backend.last(t)
		if body["service_tier"] != "priority" {
			t.Fatalf("service_tier = %v in %s", body["service_tier"], raw)
		}
		if got := header.Get("x-codex-routing-hint"); got != "model=fast-capable;tier=priority" {
			t.Fatalf("routing hint = %q", got)
		}
		if body["model"] != "fast-capable" {
			t.Fatalf("the model slug must stay unchanged: %v", body["model"])
		}
		state := ProviderReasoningState(provider("fast-capable", false))
		if state.Fast == nil || !state.Fast.On || state.Fast.Description == "" {
			t.Fatalf("reasoning state fast = %+v", state.Fast)
		}
	})
	t.Run("model without the tier", func(t *testing.T) {
		withFastModels(t, "no-tiers")
		fastCompleteOnce(t, provider("no-tiers", false))
		_, header, raw := backend.last(t)
		if strings.Contains(raw, "service_tier") || header.Get("x-codex-routing-hint") != "" {
			t.Fatalf("unsupported model sent a tier: %s", raw)
		}
		if f := ProviderReasoningState(provider("no-tiers", false)).Fast; f == nil || f.Supported || f.On {
			t.Fatalf("a model without the tier shows fast mode as unavailable, got %+v", f)
		}
	})
	t.Run("standard responses API", func(t *testing.T) {
		withFastModels(t, "fast-capable")
		fastCompleteOnce(t, provider("fast-capable", true))
		_, header, raw := backend.last(t)
		if strings.Contains(raw, "service_tier") || header.Get("x-codex-routing-hint") != "" {
			t.Fatalf("a non-ChatGPT backend got a tier: %s", raw)
		}
	})
}

func TestCodexFastModelsList(t *testing.T) {
	withFastModels(t, " GPT-X ", "")
	if got := CodexFastModels(); len(got) != 1 || got[0] != "gpt-x" {
		t.Fatalf("models = %v", got)
	}
	if got := SetCodexFastMode("gpt-y", true); len(got) != 2 {
		t.Fatalf("after on = %v", got)
	}
	if got := SetCodexFastMode("GPT-X", false); len(got) != 1 || got[0] != "gpt-y" {
		t.Fatalf("after off = %v", got)
	}
}

// fastCompleteNotices runs one turn and returns its notices; the turn must
// succeed.
func fastCompleteNotices(t *testing.T, p Provider) []string {
	t.Helper()
	ch, err := p.Complete(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("stream: %v", d.Err)
		}
		if d.Notice != "" {
			notices = append(notices, d.Notice)
		}
	}
	return notices
}

// A backend that refuses the priority tier (catalog still lists it): the
// request is retried once without service_tier and the routing hint, the
// user gets one localized note, and later requests omit the tier instead of
// failing again. Mock backend only.
func TestCodexFastModeRejectedFallsBackOnce(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var hints []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"tier-refused","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				"service_tiers":[{"id":"priority","name":"Fast","description":"2x speed, increased usage"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			hints = append(hints, r.Header.Get("x-codex-routing-hint"))
			mu.Unlock()
			if strings.Contains(string(body), `"service_tier"`) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"The requested service tier 'priority' is not available for this model.","param":"service_tier","code":"unsupported_value"}}`)
				return
			}
			codexSSE(w,
				`{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tokens := &fakeTokens{access: "test-token", accountID: "test-account"}
	models, err := ListCodexModels(context.Background(), CodexCatalogConfig{BackendURL: srv.URL, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	RegisterCodexModels(NewCapabilityRegistry(), "codex", srv.URL, models)
	oldLang := NoticeLanguage()
	SetNoticeLanguage("pl")
	t.Cleanup(func() { SetNoticeLanguage(oldLang) })
	withFastModels(t)
	SetCodexFastMode("tier-refused", true)
	p, err := NewCodex(CodexConfig{BackendURL: srv.URL, Model: "tier-refused", Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}

	notices := fastCompleteNotices(t, p)
	mu.Lock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want the refused one plus one retry", len(bodies))
	}
	if !strings.Contains(bodies[0], `"service_tier":"priority"`) || hints[0] == "" {
		t.Fatalf("first request should carry fast mode: %s / %q", bodies[0], hints[0])
	}
	if strings.Contains(bodies[1], "service_tier") || hints[1] != "" {
		t.Fatalf("retry still carries fast mode: %s / %q", bodies[1], hints[1])
	}
	var retry map[string]any
	if err := json.Unmarshal([]byte(bodies[1]), &retry); err != nil || retry["model"] != "tier-refused" {
		t.Fatalf("retry body = %s (%v)", bodies[1], err)
	}
	mu.Unlock()
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "fast mode temporarily unavailable for tier-refused until ") {
		t.Fatalf("notices = %q, want one fast-mode line with the time", notices)
	}
	if state := ProviderFastModeState(p); state.Supported || state.On {
		t.Fatalf("after the refusal fast mode must read unavailable: %+v", state)
	}

	// Next turn: no tier, no second refusal, no repeated note.
	notices = fastCompleteNotices(t, p)
	mu.Lock()
	if len(bodies) != 3 || strings.Contains(bodies[2], "service_tier") || hints[2] != "" {
		t.Fatalf("later request: %d bodies, last %s / %q", len(bodies), bodies[len(bodies)-1], hints[len(hints)-1])
	}
	mu.Unlock()
	if len(notices) != 0 {
		t.Fatalf("the note must be shown once, got %q", notices)
	}

	// After fast_mode_retry_minutes the tier is tried again (it was off
	// until restart): the next request carries it, is refused again and
	// falls back again with a new line.
	saved := fastNow
	t.Cleanup(func() { fastNow = saved })
	fastNow = func() time.Time { return saved().Add(DefaultFastModeRetry + time.Minute) }
	notices = fastCompleteNotices(t, p)
	mu.Lock()
	if len(bodies) != 5 || !strings.Contains(bodies[3], `"service_tier":"priority"`) || strings.Contains(bodies[4], "service_tier") {
		t.Fatalf("re-probe after the retry time: %d bodies", len(bodies))
	}
	mu.Unlock()
	if len(notices) != 1 {
		t.Fatalf("re-probe notices = %q", notices)
	}
}

// fast_mode_retry_minutes is a setting; the window reports its end.
func TestFastModeRetryWindow(t *testing.T) {
	SetFastModeRetry(10 * time.Minute)
	t.Cleanup(func() { SetFastModeRetry(0) })
	base := time.Date(2026, 12, 2, 14, 0, 0, 0, time.Local)
	saved := fastNow
	t.Cleanup(func() { fastNow = saved })
	fastNow = func() time.Time { return base }
	note := codexFastRejected("ttl-model")
	if note != "fast mode temporarily unavailable for ttl-model until 14:10" {
		t.Fatalf("note = %q", note)
	}
	if until := CodexFastUnavailableUntil("ttl-model"); !until.Equal(base.Add(10 * time.Minute)) {
		t.Fatalf("until = %v", until)
	}
	fastNow = func() time.Time { return base.Add(11 * time.Minute) }
	if !CodexFastUnavailableUntil("ttl-model").IsZero() {
		t.Fatal("still unavailable after the retry time")
	}
}

// Fast mode on for a model whose catalog no longer lists the priority tier:
// the request goes without it and the user is told once.
func TestCodexFastModeCatalogDroppedTierNotesOnce(t *testing.T) {
	backend := &mockCodexBackend{}
	srv := backend.server(t)
	tokens := &fakeTokens{access: "test-token", accountID: "test-account"}
	models, err := ListCodexModels(context.Background(), CodexCatalogConfig{BackendURL: srv.URL, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	RegisterCodexModels(NewCapabilityRegistry(), "codex", srv.URL, models)
	oldLang := NoticeLanguage()
	SetNoticeLanguage("en")
	t.Cleanup(func() { SetNoticeLanguage(oldLang) })
	withFastModels(t)
	SetCodexFastMode("no-tiers", true)
	p, err := NewCodex(CodexConfig{BackendURL: srv.URL, Model: "no-tiers", Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	notices := fastCompleteNotices(t, p)
	_, header, raw := backend.last(t)
	if strings.Contains(raw, "service_tier") || header.Get("x-codex-routing-hint") != "" {
		t.Fatalf("a model without the tier sent it: %s", raw)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "Fast mode is not available for no-tiers") {
		t.Fatalf("notices = %q", notices)
	}
	if again := fastCompleteNotices(t, p); len(again) != 0 {
		t.Fatalf("note repeated: %q", again)
	}
}

func TestCodexServiceTierRejectionAndStrip(t *testing.T) {
	if !isCodexServiceTierRejection(400, []byte(`{"error":{"param":"service_tier"}}`)) {
		t.Fatal("400 naming service_tier is a tier rejection")
	}
	// A structured error decides by its fields, not by its free text.
	if isCodexServiceTierRejection(400, []byte(`{"error":{"message":"service tier note: reasoning effort invalid","param":"reasoning.effort","code":"invalid_value"}}`)) {
		t.Fatal("a structured error about another field read as a tier rejection from its text")
	}
	if !isCodexServiceTierRejection(400, []byte(`{"error":{"message":"no","code":"unsupported_service_tier"}}`)) {
		t.Fatal("code naming service_tier is a tier rejection")
	}
	if !isCodexServiceTierRejection(400, []byte(`service tier priority is not available`)) {
		t.Fatal("an unstructured body naming the tier is still read")
	}
	for _, c := range []struct {
		status int
		body   string
	}{{401, `service_tier`}, {429, `service_tier`}, {500, `service_tier`}, {400, `{"error":"bad reasoning effort"}`}} {
		if isCodexServiceTierRejection(c.status, []byte(c.body)) {
			t.Fatalf("%d %s is not a tier rejection", c.status, c.body)
		}
	}
	body := withCodexServiceTier([]byte(`{"model":"m","stream":true}`), CodexFastServiceTier)
	if got := string(withoutCodexServiceTier(body)); got != `{"model":"m","stream":true}` {
		t.Fatalf("strip = %s", got)
	}
	mid := []byte(`{"service_tier":"priority","model":"m"}`)
	if got := withoutCodexServiceTier(mid); hasCodexServiceTier(got) {
		t.Fatalf("strip (not last) = %s", got)
	}
}
