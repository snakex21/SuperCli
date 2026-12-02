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
				{"slug":"no-tiers","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}]}]}`)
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
		t.Fatal("a model without service_tiers must not offer fast mode")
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
		if ProviderReasoningState(provider("no-tiers", false)).Fast != nil {
			t.Fatal("no fast control for a model without the tier")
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
