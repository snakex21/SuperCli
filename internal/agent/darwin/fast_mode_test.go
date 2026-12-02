package darwin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

type darwinFastTokens struct{}

func (darwinFastTokens) Token(context.Context) (string, string, error) {
	return "test-token", "test-account", nil
}
func (darwinFastTokens) Refresh(context.Context) (string, error) { return "test-token", nil }

// darwin_fast_mode reaches both the candidates (full agent loops) and the
// judge; the main chat's per-model setting stays off. Mock Codex backend.
func TestDarwinCandidatesAndJudgeFollowDarwinFastMode(t *testing.T) {
	var mu sync.Mutex
	var tiers []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"darwin-fast","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				"service_tiers":[{"id":"priority","name":"Fast","description":"1.5x speed, increased usage"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			tiers = append(tiers, body["service_tier"])
			mu.Unlock()
			delta, _ := json.Marshal(`{"winner":0,"score":0.9,"reason":"tests pass"}`)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\n", delta)
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	models, err := llm.ListCodexModels(context.Background(), llm.CodexCatalogConfig{BackendURL: srv.URL, Tokens: darwinFastTokens{}})
	if err != nil {
		t.Fatal(err)
	}
	llm.RegisterCodexModels(llm.NewCapabilityRegistry(), "codex", srv.URL, models)
	old := llm.CodexFastModels()
	llm.SetCodexFastModels(nil)
	t.Cleanup(func() { llm.SetCodexFastModels(old); llm.SetCodexFastRoles(nil) })

	on, off := true, false
	for _, tc := range []struct {
		name string
		mode *bool
		want bool
	}{{"on", &on, true}, {"off", &off, false}} {
		t.Run(tc.name, func(t *testing.T) {
			llm.SetCodexFastRoles(map[string]*bool{llm.FastRoleDarwin: tc.mode})
			mu.Lock()
			tiers = nil
			mu.Unlock()
			p, err := llm.NewCodex(llm.CodexConfig{BackendURL: srv.URL, Model: "darwin-fast", Tokens: darwinFastTokens{}})
			if err != nil {
				t.Fatal(err)
			}
			reg := tools.NewRegistry()
			dt := NewDarwinTool(p, reg, t.TempDir(), "Reply with a test result; do not use tools.")
			dt.SetSequential(true)
			dt.SetLoopFactory(AgentLoopAdapter(reg, nil))
			dt.SetModels([]llm.Provider{p, p})
			dt.SetJudgeProvider(p)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			res, err := dt.run(ctx, json.RawMessage(`{"prompt":"test","pool_size":2,"judge":"llm","no_worktree":true}`))
			if err != nil || res.Err != nil {
				t.Fatalf("Darwin: %v %v", err, res.Err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(tiers) != 3 {
				t.Fatalf("requests=%d want 2 candidates + judge", len(tiers))
			}
			for i, got := range tiers {
				if (got == "priority") != tc.want {
					t.Fatalf("request %d service_tier=%v want fast %v", i, got, tc.want)
				}
			}
		})
	}
}
