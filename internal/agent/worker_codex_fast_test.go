package agent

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

	"supercli/internal/llm"
)

type workerFastTokens struct{}

func (workerFastTokens) Token(context.Context) (string, string, error) {
	return "test-token", "test-account", nil
}
func (workerFastTokens) Refresh(context.Context) (string, error) { return "test-token", nil }

// A worker delegated by the coordinator onto a Codex model with fast mode on
// sends service_tier "priority" and the routing hint exactly like the main
// chat: both run the same in-process CodexProvider request builder, which
// reads the per-model setting (codex_fast_models). Mock backend only.
func TestWorkerOnCodexFastModelSendsPriorityTier(t *testing.T) {
	var mu sync.Mutex
	var bodies, hints []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"worker-fast","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				"service_tiers":[{"id":"priority","name":"Fast","description":"2x speed, increased usage"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			hints = append(hints, r.Header.Get("x-codex-routing-hint"))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			for _, e := range []string{
				`{"type":"response.output_text.delta","delta":"worker done"}`,
				`{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", e)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	models, err := llm.ListCodexModels(context.Background(), llm.CodexCatalogConfig{BackendURL: srv.URL, Tokens: workerFastTokens{}})
	if err != nil {
		t.Fatal(err)
	}
	llm.RegisterCodexModels(llm.NewCapabilityRegistry(), "codex", srv.URL, models)
	old := llm.CodexFastModels()
	llm.SetCodexFastModels([]string{"worker-fast"})
	t.Cleanup(func() { llm.SetCodexFastModels(old) })

	worker, err := llm.NewCodex(llm.CodexConfig{BackendURL: srv.URL, Model: "worker-fast", Tokens: workerFastTokens{}})
	if err != nil {
		t.Fatal(err)
	}
	if !llm.ProviderFastModeState(worker).On {
		t.Fatal("fast mode should be on for the worker's model")
	}

	var got []llm.Provider
	at := newModelTestTool(t, &got)
	at.WorkerProvider = worker
	res, err := at.execute(context.Background(), json.RawMessage(`{"prompt":"do it"}`))
	if err != nil || res.Err != nil {
		t.Fatalf("execute: err=%v resErr=%v", err, res.Err)
	}
	if len(got) != 1 || got[0] != llm.Provider(worker) {
		t.Fatalf("worker should run on the Codex provider, got %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 {
		t.Fatal("the worker sent no request to the mock backend")
	}
	for i, raw := range bodies {
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatalf("request %d is not JSON: %v", i, err)
		}
		if body["service_tier"] != "priority" {
			t.Fatalf("worker request %d: service_tier = %v", i, body["service_tier"])
		}
		if hints[i] != "model=worker-fast;tier=priority" {
			t.Fatalf("worker request %d: routing hint = %q", i, hints[i])
		}
	}
}
